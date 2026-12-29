// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"bytes"
	"crypto/md5" //nolint:gosec // S3's multipart ETag is an MD5 of MD5s by definition
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

// minPartSize is the least every part but the last must hold.
const minPartSize = 5 << 20

func noSuchUpload() *awsproto.Error {
	return s3err(
		http.StatusNotFound,
		"NoSuchUpload",
		"The specified upload does not exist. The upload ID may be invalid, or the upload may have been aborted or completed.",
	)
}

func (s *Service) createUpload(w http.ResponseWriter, r *http.Request, bucketName, key string) *awsproto.Error {
	u := &upload{
		ID:      awsproto.RandomString(32, "abcdefghijklmnopqrstuvwxyz0123456789"),
		Key:     key,
		Header:  objectHeaders(r),
		Created: s.now(),
		Parts:   map[int]*part{},
	}
	if t := r.Header.Get("X-Amz-Tagging"); t != "" {
		u.Tagging = taggingFromQuery(t)
	}
	s.mu.Lock()
	b, ok := s.buckets[bucketName]
	if !ok {
		s.mu.Unlock()
		return noSuchBucket(bucketName)
	}
	if err := s.store.saveUpload(bucketName, u); err != nil {
		s.mu.Unlock()
		return internalErr(err)
	}
	b.uploads[u.ID] = u
	s.mu.Unlock()
	if alg := r.Header.Get("X-Amz-Checksum-Algorithm"); alg != "" {
		w.Header().Set("X-Amz-Checksum-Algorithm", alg)
	}
	awsproto.WriteXML(w, http.StatusOK, struct {
		XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
		XMLNS    string   `xml:"xmlns,attr"`
		Bucket   string   `xml:"Bucket"`
		Key      string   `xml:"Key"`
		UploadID string   `xml:"UploadId"`
	}{XMLNS: xmlns, Bucket: bucketName, Key: key, UploadID: u.ID})
	return nil
}

// findUpload is called with s.mu held.
func (s *Service) findUpload(bucketName, key, id string) (*bucket, *upload, *awsproto.Error) {
	b, ok := s.buckets[bucketName]
	if !ok {
		return nil, nil, noSuchBucket(bucketName)
	}
	u, ok := b.uploads[id]
	if !ok || (key != "" && u.Key != key) {
		return nil, nil, noSuchUpload()
	}
	return b, u, nil
}

func (s *Service) uploadPart(
	w http.ResponseWriter,
	r *http.Request,
	bucketName, key string,
	q url.Values,
) *awsproto.Error {
	n, err := strconv.Atoi(q.Get("partNumber"))
	if err != nil || n < 1 || n > 10000 {
		return s3err(
			http.StatusBadRequest,
			"InvalidArgument",
			"Part number must be an integer between 1 and 10000, inclusive",
		)
	}
	id := q.Get("uploadId")
	s.mu.RLock()
	_, _, aerr := s.findUpload(bucketName, key, id)
	s.mu.RUnlock()
	if aerr != nil {
		return aerr
	}
	copied := r.Header.Get("X-Amz-Copy-Source") != ""
	var data []byte
	var checksumAlg, checksum string
	if copied {
		data, aerr = s.copiedPart(r)
	} else {
		var p *Payload
		if p, aerr = payload(r); aerr == nil {
			data, checksumAlg, checksum = p.Data, p.ChecksumAlgorithm, p.Checksum
		}
	}
	if aerr != nil {
		return aerr
	}
	blob, err := s.store.putBlob(data)
	if err != nil {
		return internalErr(err)
	}
	now := s.now()
	p := &part{Blob: blob, Size: int64(len(data)), ETag: md5ETag(data), LastModified: now}
	if aerr := s.savePart(bucketName, key, id, n, p); aerr != nil {
		s.store.removeBlob(blob)
		return aerr
	}
	if copied {
		awsproto.WriteXML(w, http.StatusOK, struct {
			XMLName      xml.Name `xml:"CopyPartResult"`
			XMLNS        string   `xml:"xmlns,attr"`
			LastModified string   `xml:"LastModified"`
			ETag         string   `xml:"ETag"`
		}{XMLNS: xmlns, LastModified: isoTime(now), ETag: p.ETag})
		return nil
	}
	if checksumAlg != "" {
		w.Header().Set("X-Amz-Checksum-"+checksumAlg, checksum)
	}
	w.Header().Set("ETag", p.ETag)
	return nil
}

// copiedPart reads an UploadPartCopy's source, cut to its range.
func (s *Service) copiedPart(r *http.Request) ([]byte, *awsproto.Error) {
	_, _, _, data, aerr := s.copySource(r)
	if aerr != nil {
		return nil, aerr
	}
	rng := r.Header.Get("X-Amz-Copy-Source-Range")
	if rng == "" {
		return data, nil
	}
	start, end, ok := parseRange(rng, int64(len(data)))
	if !ok {
		return nil, s3err(
			http.StatusBadRequest,
			"InvalidArgument",
			"The x-amz-copy-source-range value must be of the form bytes=first-last where first and last are the zero-based offsets of the first and last bytes to copy",
		)
	}
	return data[start : end+1], nil
}

// savePart records part n of an upload, persisted before it is visible,
// and drops the blob of the part it replaces.
func (s *Service) savePart(bucketName, key, id string, n int, p *part) *awsproto.Error {
	s.mu.Lock()
	_, u, aerr := s.findUpload(bucketName, key, id)
	if aerr != nil {
		s.mu.Unlock()
		return aerr
	}
	old := u.Parts[n]
	next := *u
	next.Parts = make(map[int]*part, len(u.Parts)+1)
	for k, v := range u.Parts {
		next.Parts[k] = v
	}
	next.Parts[n] = p
	if err := s.store.saveUpload(bucketName, &next); err != nil {
		s.mu.Unlock()
		return internalErr(err)
	}
	u.Parts = next.Parts
	s.mu.Unlock()
	if old != nil {
		s.store.removeBlob(old.Blob)
	}
	return nil
}

func (s *Service) completeUpload(w http.ResponseWriter, r *http.Request, bucketName, key, id string) *awsproto.Error {
	pl, aerr := payload(r)
	if aerr != nil {
		return aerr
	}
	var req struct {
		Parts []completedPart `xml:"Part"`
	}
	if err := xml.Unmarshal(pl.Data, &req); err != nil || len(req.Parts) == 0 {
		return s3err(
			http.StatusBadRequest,
			"MalformedXML",
			"The XML you provided was not well-formed or did not validate against our published schema",
		)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, u, aerr := s.findUpload(bucketName, key, id)
	if aerr != nil {
		return aerr
	}
	data, sizes, etag, aerr := s.assemble(u, req.Parts)
	if aerr != nil {
		return aerr
	}
	blob, err := s.store.putBlob(data)
	if err != nil {
		return internalErr(err)
	}
	v := &version{
		Blob: blob, Size: int64(len(data)), ETag: etag, LastModified: s.now(), Header: u.Header, Tagging: u.Tagging,
		Parts: sizes,
	}
	res, aerr := s.addVersion(b, key, v)
	if aerr != nil {
		s.store.removeBlob(blob)
		return aerr
	}
	if err := s.store.removeUpload(bucketName, id); err != nil {
		return internalErr(err)
	}
	delete(b.uploads, id)
	for _, p := range u.Parts {
		s.store.removeBlob(p.Blob)
	}
	res.setHeaders(w)
	awsproto.WriteXML(w, http.StatusOK, struct {
		XMLName  xml.Name `xml:"CompleteMultipartUploadResult"`
		XMLNS    string   `xml:"xmlns,attr"`
		Location string   `xml:"Location"`
		Bucket   string   `xml:"Bucket"`
		Key      string   `xml:"Key"`
		ETag     string   `xml:"ETag"`
	}{XMLNS: xmlns, Location: "/" + bucketName + "/" + key, Bucket: bucketName, Key: key, ETag: etag})
	return nil
}

// completedPart is one part a CompleteMultipartUpload names.
type completedPart struct {
	ETag       string `xml:"ETag"`
	PartNumber int    `xml:"PartNumber"`
}

// assemble joins the parts a completion names, checked as S3 checks them,
// and returns the object's bytes, its part sizes and its ETag. Called with
// s.mu held.
func (s *Service) assemble(u *upload, parts []completedPart) ([]byte, []int64, string, *awsproto.Error) {
	var data bytes.Buffer
	var sums []byte
	sizes := make([]int64, 0, len(parts))
	prev := 0
	for i, p := range parts {
		stored, ok := u.Parts[p.PartNumber]
		if !ok || strings.Trim(p.ETag, `"`) != strings.Trim(stored.ETag, `"`) {
			return nil, nil, "", s3err(
				http.StatusBadRequest,
				"InvalidPart",
				"One or more of the specified parts could not be found. The part may not have been uploaded, or the specified entity tag may not match the part's entity tag.",
			)
		}
		if p.PartNumber <= prev {
			return nil, nil, "", s3err(
				http.StatusBadRequest,
				"InvalidPartOrder",
				"The list of parts was not in ascending order. The parts list must be specified in order by part number.",
			)
		}
		if i < len(parts)-1 && stored.Size < minPartSize {
			return nil, nil, "", s3err(
				http.StatusBadRequest,
				"EntityTooSmall",
				"Your proposed upload is smaller than the minimum allowed object size.",
			)
		}
		prev = p.PartNumber
		chunk, err := s.store.blob(stored.Blob)
		if err != nil {
			return nil, nil, "", internalErr(err)
		}
		raw, err := hex.DecodeString(strings.Trim(stored.ETag, `"`))
		if err != nil {
			return nil, nil, "", internalErr(err)
		}
		data.Write(chunk)
		sizes = append(sizes, int64(len(chunk)))
		sums = append(sums, raw...)
	}
	sum := md5.Sum(sums) //nolint:gosec // see the import
	return data.Bytes(), sizes, fmt.Sprintf(`"%s-%d"`, hex.EncodeToString(sum[:]), len(parts)), nil
}

func (s *Service) abortUpload(w http.ResponseWriter, bucketName, id string) *awsproto.Error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, u, err := s.findUpload(bucketName, "", id)
	if err != nil {
		return err
	}
	if err := s.store.removeUpload(bucketName, id); err != nil {
		return internalErr(err)
	}
	delete(b.uploads, id)
	for _, p := range u.Parts {
		s.store.removeBlob(p.Blob)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Service) listParts(w http.ResponseWriter, bucketName, key string, q url.Values) *awsproto.Error {
	type partXML struct {
		ETag         string `xml:"ETag"`
		LastModified string `xml:"LastModified"`
		PartNumber   int    `xml:"PartNumber"`
		Size         int64  `xml:"Size"`
	}
	id := q.Get("uploadId")
	maxParts := 1000
	if n, err := strconv.Atoi(q.Get("max-parts")); err == nil && n >= 0 {
		maxParts = min(n, 1000)
	}
	marker := 0
	if pm := q.Get("part-number-marker"); pm != "" {
		n, err := strconv.Atoi(pm)
		if err != nil || n < 0 {
			return s3err(http.StatusBadRequest, "InvalidArgument", "part-number-marker must be a non-negative integer")
		}
		marker = n
	}
	out := struct {
		XMLName              xml.Name  `xml:"ListPartsResult"`
		XMLNS                string    `xml:"xmlns,attr"`
		Bucket               string    `xml:"Bucket"`
		Key                  string    `xml:"Key"`
		UploadID             string    `xml:"UploadId"`
		StorageClass         string    `xml:"StorageClass"`
		Parts                []partXML `xml:"Part"`
		PartNumberMarker     int       `xml:"PartNumberMarker"`
		NextPartNumberMarker int       `xml:"NextPartNumberMarker"`
		MaxParts             int       `xml:"MaxParts"`
		IsTruncated          bool      `xml:"IsTruncated"`
	}{XMLNS: xmlns, Bucket: bucketName, Key: key, UploadID: id, StorageClass: standardClass, PartNumberMarker: marker, MaxParts: maxParts}
	s.mu.RLock()
	_, u, err := s.findUpload(bucketName, key, id)
	var all []partXML
	if err == nil {
		for n, p := range u.Parts {
			if n > marker {
				all = append(all, partXML{PartNumber: n, ETag: p.ETag, Size: p.Size, LastModified: isoTime(p.LastModified)})
			}
		}
	}
	s.mu.RUnlock()
	if err != nil {
		return err
	}
	sort.Slice(all, func(i, j int) bool { return all[i].PartNumber < all[j].PartNumber })
	if len(all) > maxParts {
		all, out.IsTruncated = all[:maxParts], true
	}
	out.Parts = all
	if len(all) > 0 {
		out.NextPartNumberMarker = all[len(all)-1].PartNumber
	}
	awsproto.WriteXML(w, http.StatusOK, out)
	return nil
}

// uploadsUnder returns a bucket's uploads whose keys start with prefix, in
// listing order: by key, then by when they began.
func (s *Service) uploadsUnder(bucketName, prefix string) ([]*upload, *awsproto.Error) {
	s.mu.RLock()
	b, ok := s.buckets[bucketName]
	var all []*upload
	if ok {
		for _, u := range b.uploads {
			if strings.HasPrefix(u.Key, prefix) {
				all = append(all, u)
			}
		}
	}
	s.mu.RUnlock()
	if !ok {
		return nil, noSuchBucket(bucketName)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Key != all[j].Key {
			return all[i].Key < all[j].Key
		}
		if !all[i].Created.Equal(all[j].Created) {
			return all[i].Created.Before(all[j].Created)
		}
		return all[i].ID < all[j].ID
	})
	return all, nil
}

// afterUploadMarkers drops the uploads a page already returned: key-marker
// alone resumes after that key; with upload-id-marker, after that upload of
// that key.
func afterUploadMarkers(all []*upload, keyMarker, idMarker string) []*upload {
	passed := idMarker == ""
	for i, u := range all {
		if u.Key < keyMarker || (u.Key == keyMarker && passed && idMarker == "") {
			continue
		}
		if u.Key == keyMarker && !passed {
			passed = u.ID == idMarker
			continue
		}
		return all[i:]
	}
	return nil
}

func (s *Service) listUploads(w http.ResponseWriter, bucketName string, q url.Values) *awsproto.Error {
	type uploadXML struct {
		Key          string `xml:"Key"`
		UploadID     string `xml:"UploadId"`
		Initiated    string `xml:"Initiated"`
		StorageClass string `xml:"StorageClass"`
	}
	prefix := q.Get("prefix")
	maxUploads := 1000
	if n, err := strconv.Atoi(q.Get("max-uploads")); err == nil && n >= 0 {
		maxUploads = min(n, 1000)
	}
	keyMarker, idMarker := q.Get("key-marker"), q.Get("upload-id-marker")
	out := struct {
		XMLName            xml.Name    `xml:"ListMultipartUploadsResult"`
		XMLNS              string      `xml:"xmlns,attr"`
		Bucket             string      `xml:"Bucket"`
		Prefix             string      `xml:"Prefix"`
		KeyMarker          string      `xml:"KeyMarker"`
		UploadIDMarker     string      `xml:"UploadIdMarker"`
		NextKeyMarker      string      `xml:"NextKeyMarker,omitempty"`
		NextUploadIDMarker string      `xml:"NextUploadIdMarker,omitempty"`
		Uploads            []uploadXML `xml:"Upload"`
		MaxUploads         int         `xml:"MaxUploads"`
		IsTruncated        bool        `xml:"IsTruncated"`
	}{XMLNS: xmlns, Bucket: bucketName, Prefix: prefix, KeyMarker: keyMarker, UploadIDMarker: idMarker, MaxUploads: maxUploads}
	all, aerr := s.uploadsUnder(bucketName, prefix)
	if aerr != nil {
		return aerr
	}
	for _, u := range afterUploadMarkers(all, keyMarker, idMarker) {
		if len(out.Uploads) >= maxUploads {
			out.IsTruncated = true
			break
		}
		out.Uploads = append(
			out.Uploads,
			uploadXML{Key: u.Key, UploadID: u.ID, Initiated: isoTime(u.Created), StorageClass: standardClass},
		)
		out.NextKeyMarker, out.NextUploadIDMarker = u.Key, u.ID
	}
	if !out.IsTruncated {
		out.NextKeyMarker, out.NextUploadIDMarker = "", ""
	}
	awsproto.WriteXML(w, http.StatusOK, out)
	return nil
}
