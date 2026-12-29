// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package s3 emulates Amazon S3's REST API in memory: buckets, objects,
// listing (v1 and v2, prefixes and delimiters), batch delete, copy, ranged and
// conditional reads, multipart uploads, and bucket subresources (policy,
// versioning, tagging, cors, ...) stored as the documents they were put as.
package s3

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"hash/crc32"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

const xmlns = "http://s3.amazonaws.com/doc/2006-03-01/"

// Service is the S3 emulator.
type Service struct {
	mu      sync.RWMutex
	buckets map[string]*bucket
}

type bucket struct {
	name         string
	region       string
	created      time.Time
	objects      map[string]*object
	uploads      map[string]*upload
	subresources map[string][]byte
}

type object struct {
	key          string
	data         []byte
	etag         string
	lastModified time.Time
	header       http.Header // Content-Type, Cache-Control, x-amz-meta-*, ...
	tagging      []byte
}

type upload struct {
	key     string
	id      string
	header  http.Header
	created time.Time
	parts   map[int]*part
}

type part struct {
	data []byte
	etag string
}

// New returns an empty S3 emulator.
func New() *Service { return &Service{buckets: map[string]*bucket{}} }

// storedHeaders are the request headers an object keeps and returns.
var storedHeaders = []string{
	"Content-Type",
	"Content-Encoding",
	"Content-Disposition",
	"Content-Language",
	"Cache-Control",
	"Expires",
	"X-Amz-Website-Redirect-Location",
	"X-Amz-Storage-Class",
	"X-Amz-Server-Side-Encryption",
}

// bucketSubresources are stored as put; the value is what GET answers before any PUT
// (a document, or "!Code" for an error with that code).
var bucketSubresources = map[string]string{
	"versioning":          `<VersioningConfiguration xmlns="` + xmlns + `"/>`,
	"acl":                 `<AccessControlPolicy xmlns="` + xmlns + `"><Owner><ID>` + ownerID + `</ID><DisplayName>localaws</DisplayName></Owner><AccessControlList><Grant><Grantee xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:type="CanonicalUser"><ID>` + ownerID + `</ID><DisplayName>localaws</DisplayName></Grantee><Permission>FULL_CONTROL</Permission></Grant></AccessControlList></AccessControlPolicy>`,
	"policy":              "!NoSuchBucketPolicy",
	"tagging":             "!NoSuchTagSet",
	"cors":                "!NoSuchCORSConfiguration",
	"website":             "!NoSuchWebsiteConfiguration",
	"lifecycle":           "!NoSuchLifecycleConfiguration",
	"encryption":          "!ServerSideEncryptionConfigurationNotFoundError",
	"replication":         "!ReplicationConfigurationNotFoundError",
	"publicAccessBlock":   "!NoSuchPublicAccessBlockConfiguration",
	"ownershipControls":   "!OwnershipControlsNotFoundError",
	"object-lock":         "!ObjectLockConfigurationNotFoundError",
	"notification":        `<NotificationConfiguration xmlns="` + xmlns + `"/>`,
	"logging":             `<BucketLoggingStatus xmlns="` + xmlns + `"/>`,
	"accelerate":          `<AccelerateConfiguration xmlns="` + xmlns + `"/>`,
	"requestPayment":      `<RequestPaymentConfiguration xmlns="` + xmlns + `"><Payer>BucketOwner</Payer></RequestPaymentConfiguration>`,
	"intelligent-tiering": `<ListBucketIntelligentTieringConfigurationsOutput xmlns="` + xmlns + `"><IsTruncated>false</IsTruncated></ListBucketIntelligentTieringConfigurationsOutput>`,
}

const ownerID = "75aa57f09aa0c8caeab4f8c24e99d10f8e7faeebf76c078efc7c6caea54ba06a"

func s3err(status int, code, msg string) *awsproto.Error {
	return &awsproto.Error{Status: status, Code: code, Message: msg, Sender: status < 500}
}

func writeErr(w http.ResponseWriter, r *http.Request, e *awsproto.Error, resource string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(e.Status)
	if r.Method == http.MethodHead {
		return
	}
	fmt.Fprintf(w, `%s<Error><Code>%s</Code><Message>%s</Message><Resource>%s</Resource><RequestId>%s</RequestId></Error>`,
		xml.Header, e.Code, awsproto.EscapeXML(e.Message), awsproto.EscapeXML(resource), awsproto.NewID())
}

func noSuchBucket(name string) *awsproto.Error {
	return s3err(http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist: "+name)
}

// bucketAndKey splits a request into its bucket and key, from a virtual-hosted
// name (bucket.s3.localhost, bucket.localhost) or else the path.
func bucketAndKey(r *http.Request) (string, string) {
	host := r.Host
	if h, _, ok := strings.Cut(host, ":"); ok {
		host = h
	}
	for _, suffix := range []string{".s3.localhost.localstack.cloud", ".s3.localhost", ".localhost"} {
		if b, ok := strings.CutSuffix(host, suffix); ok && b != "" && b != "s3" && !strings.HasPrefix(b, "s3.") {
			return b, strings.TrimPrefix(r.URL.Path, "/")
		}
	}
	p := strings.TrimPrefix(r.URL.Path, "/")
	b, k, _ := strings.Cut(p, "/")
	return b, k
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	bucketName, key := bucketAndKey(r)
	q := r.URL.Query()
	w.Header().Set("X-Amz-Request-Id", awsproto.NewID())
	resource := "/" + bucketName
	if key != "" {
		resource += "/" + key
	}
	var err *awsproto.Error
	switch {
	case bucketName == "":
		if r.Method != http.MethodGet {
			err = s3err(
				http.StatusMethodNotAllowed,
				"MethodNotAllowed",
				"The specified method is not allowed against this resource.",
			)
			break
		}
		awsproto.SetOperation(r, "ListBuckets")
		err = s.listBuckets(w)
	case key == "":
		err = s.serveBucket(w, r, bucketName, q)
	default:
		err = s.serveObject(w, r, bucketName, key, q)
	}
	if err != nil {
		writeErr(w, r, err, resource)
	}
}

func (s *Service) serveBucket(w http.ResponseWriter, r *http.Request, name string, q url.Values) *awsproto.Error {
	for sub := range bucketSubresources {
		if q.Has(sub) {
			return s.bucketSubresource(w, r, name, sub)
		}
	}
	switch r.Method {
	case http.MethodPut:
		awsproto.SetOperation(r, "CreateBucket")
		return s.createBucket(w, r, name)
	case http.MethodDelete:
		awsproto.SetOperation(r, "DeleteBucket")
		return s.deleteBucket(w, name)
	case http.MethodHead:
		awsproto.SetOperation(r, "HeadBucket")
		b, err := s.bucket(name)
		if err != nil {
			return err
		}
		w.Header().Set("X-Amz-Bucket-Region", b.region)
		return nil
	case http.MethodPost:
		if q.Has("delete") {
			awsproto.SetOperation(r, "DeleteObjects")
			return s.deleteObjects(w, r, name)
		}
	case http.MethodGet:
		switch {
		case q.Has("location"):
			awsproto.SetOperation(r, "GetBucketLocation")
			b, err := s.bucket(name)
			if err != nil {
				return err
			}
			loc := b.region
			if loc == "us-east-1" {
				loc = ""
			}
			fmt.Fprintf(w, `%s<LocationConstraint xmlns="%s">%s</LocationConstraint>`, xml.Header, xmlns, loc)
			return nil
		case q.Has("uploads"):
			awsproto.SetOperation(r, "ListMultipartUploads")
			return s.listUploads(w, name)
		case q.Has("versions"):
			awsproto.SetOperation(r, "ListObjectVersions")
			return s.listObjectVersions(w, name, q)
		case q.Get("list-type") == "2":
			awsproto.SetOperation(r, "ListObjectsV2")
			return s.listObjects(w, name, q, true)
		default:
			awsproto.SetOperation(r, "ListObjects")
			return s.listObjects(w, name, q, false)
		}
	}
	return s3err(
		http.StatusMethodNotAllowed,
		"MethodNotAllowed",
		"The specified method is not allowed against this resource.",
	)
}

func (s *Service) serveObject(
	w http.ResponseWriter,
	r *http.Request,
	bucketName, key string,
	q url.Values,
) *awsproto.Error {
	switch r.Method {
	case http.MethodPut:
		return s.putObjectRoute(w, r, bucketName, key, q)
	case http.MethodGet, http.MethodHead:
		return s.getObjectRoute(w, r, bucketName, key, q)
	case http.MethodDelete:
		return s.deleteObjectRoute(w, r, bucketName, key, q)
	case http.MethodPost:
		if q.Has("uploads") {
			awsproto.SetOperation(r, "CreateMultipartUpload")
			return s.createUpload(w, r, bucketName, key)
		}
		if q.Has("uploadId") {
			awsproto.SetOperation(r, "CompleteMultipartUpload")
			return s.completeUpload(w, r, bucketName, key, q.Get("uploadId"))
		}
	}
	return methodNotAllowed()
}

func methodNotAllowed() *awsproto.Error {
	return s3err(
		http.StatusMethodNotAllowed,
		"MethodNotAllowed",
		"The specified method is not allowed against this resource.",
	)
}

func (s *Service) putObjectRoute(
	w http.ResponseWriter,
	r *http.Request,
	bucketName, key string,
	q url.Values,
) *awsproto.Error {
	switch {
	case q.Has("uploadId"):
		awsproto.SetOperation(r, "UploadPart")
		return s.uploadPart(w, r, bucketName, q)
	case q.Has("tagging"):
		awsproto.SetOperation(r, "PutObjectTagging")
		return s.putObjectTagging(r, bucketName, key)
	case r.Header.Get("X-Amz-Copy-Source") != "":
		awsproto.SetOperation(r, "CopyObject")
		return s.copyObject(w, r, bucketName, key)
	default:
		awsproto.SetOperation(r, "PutObject")
		return s.putObject(w, r, bucketName, key)
	}
}

func (s *Service) getObjectRoute(
	w http.ResponseWriter,
	r *http.Request,
	bucketName, key string,
	q url.Values,
) *awsproto.Error {
	switch {
	case q.Has("uploadId"):
		awsproto.SetOperation(r, "ListParts")
		return s.listParts(w, bucketName, key, q.Get("uploadId"))
	case q.Has("tagging"):
		awsproto.SetOperation(r, "GetObjectTagging")
		return s.getObjectTagging(w, bucketName, key)
	case q.Has("acl"):
		awsproto.SetOperation(r, "GetObjectAcl")
		_, err := s.object(bucketName, key)
		if err == nil {
			// The status is already sent; a write that fails here has no one left to tell.
			_, _ = w.Write([]byte(xml.Header + bucketSubresources["acl"])) //nolint:errcheck // see above
		}
		return err
	case r.Method == http.MethodHead:
		awsproto.SetOperation(r, "HeadObject")
	default:
		awsproto.SetOperation(r, "GetObject")
	}
	return s.getObject(w, r, bucketName, key)
}

func (s *Service) deleteObjectRoute(
	w http.ResponseWriter,
	r *http.Request,
	bucketName, key string,
	q url.Values,
) *awsproto.Error {
	if q.Has("uploadId") {
		awsproto.SetOperation(r, "AbortMultipartUpload")
		return s.abortUpload(w, bucketName, q.Get("uploadId"))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.buckets[bucketName]
	if q.Has("tagging") {
		awsproto.SetOperation(r, "DeleteObjectTagging")
		if o, found := b.objects[key]; ok && found {
			o.tagging = nil
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	awsproto.SetOperation(r, "DeleteObject")
	if !ok {
		return noSuchBucket(bucketName)
	}
	delete(b.objects, key)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---- buckets ----

func (s *Service) bucket(name string) (*bucket, *awsproto.Error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok := s.buckets[name]
	if !ok {
		return nil, noSuchBucket(name)
	}
	return b, nil
}

var bucketNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.\-_]{1,61}[a-z0-9]$`)

func (s *Service) createBucket(w http.ResponseWriter, r *http.Request, name string) *awsproto.Error {
	if !bucketNameRE.MatchString(name) {
		return s3err(http.StatusBadRequest, "InvalidBucketName", "The specified bucket is not valid.")
	}
	region := awsproto.Region(r)
	body, _ := awsproto.ReadBody(r)
	var cfg struct {
		LocationConstraint string `xml:"LocationConstraint"`
	}
	if len(bytes.TrimSpace(body)) > 0 && xml.Unmarshal(body, &cfg) == nil && cfg.LocationConstraint != "" {
		region = cfg.LocationConstraint
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.buckets[name]; ok {
		return s3err(
			http.StatusConflict,
			"BucketAlreadyOwnedByYou",
			"Your previous request to create the named bucket succeeded and you already own it.",
		)
	}
	s.buckets[name] = &bucket{
		name:         name,
		region:       region,
		created:      time.Now().UTC(),
		objects:      map[string]*object{},
		uploads:      map[string]*upload{},
		subresources: map[string][]byte{},
	}
	w.Header().Set("Location", "/"+name)
	return nil
}

func (s *Service) deleteBucket(w http.ResponseWriter, name string) *awsproto.Error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.buckets[name]
	if !ok {
		return noSuchBucket(name)
	}
	if len(b.objects) > 0 {
		return s3err(http.StatusConflict, "BucketNotEmpty", "The bucket you tried to delete is not empty")
	}
	delete(s.buckets, name)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Service) listBuckets(w http.ResponseWriter) *awsproto.Error {
	type bucketXML struct {
		Name         string `xml:"Name"`
		CreationDate string `xml:"CreationDate"`
		BucketRegion string `xml:"BucketRegion"`
	}
	type owner struct {
		ID          string `xml:"ID"`
		DisplayName string `xml:"DisplayName"`
	}
	out := struct {
		XMLName xml.Name    `xml:"ListAllMyBucketsResult"`
		XMLNS   string      `xml:"xmlns,attr"`
		Owner   owner       `xml:"Owner"`
		Buckets []bucketXML `xml:"Buckets>Bucket"`
	}{XMLNS: xmlns, Owner: owner{ownerID, "localaws"}}
	s.mu.RLock()
	for _, b := range s.buckets {
		out.Buckets = append(out.Buckets, bucketXML{b.name, isoTime(b.created), b.region})
	}
	s.mu.RUnlock()
	sort.Slice(out.Buckets, func(i, j int) bool { return out.Buckets[i].Name < out.Buckets[j].Name })
	awsproto.WriteXML(w, http.StatusOK, out)
	return nil
}

func (s *Service) bucketSubresource(w http.ResponseWriter, r *http.Request, name, sub string) *awsproto.Error {
	op := strings.ToUpper(sub[:1]) + strings.ReplaceAll(sub[1:], "-", "")
	switch r.Method {
	case http.MethodPut:
		awsproto.SetOperation(r, "PutBucket"+op)
		body, err := awsproto.ReadBody(r)
		if err != nil {
			return s3err(http.StatusBadRequest, "IncompleteBody", err.Error())
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		b, ok := s.buckets[name]
		if !ok {
			return noSuchBucket(name)
		}
		b.subresources[sub] = body
		if sub == "policy" {
			w.WriteHeader(http.StatusNoContent)
		}
		return nil
	case http.MethodDelete:
		awsproto.SetOperation(r, "DeleteBucket"+op)
		s.mu.Lock()
		defer s.mu.Unlock()
		b, ok := s.buckets[name]
		if !ok {
			return noSuchBucket(name)
		}
		delete(b.subresources, sub)
		w.WriteHeader(http.StatusNoContent)
		return nil
	case http.MethodGet:
		awsproto.SetOperation(r, "GetBucket"+op)
		s.mu.RLock()
		defer s.mu.RUnlock()
		b, ok := s.buckets[name]
		if !ok {
			return noSuchBucket(name)
		}
		if doc, ok := b.subresources[sub]; ok {
			if sub == "policy" {
				w.Header().Set("Content-Type", "application/json")
			} else {
				w.Header().Set("Content-Type", "application/xml")
			}
			_, _ = w.Write(doc)
			return nil
		}
		def := bucketSubresources[sub]
		if code, ok := strings.CutPrefix(def, "!"); ok {
			return s3err(http.StatusNotFound, code, "The "+sub+" configuration does not exist")
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(xml.Header + def))
		return nil
	}
	return s3err(
		http.StatusMethodNotAllowed,
		"MethodNotAllowed",
		"The specified method is not allowed against this resource.",
	)
}

// ---- objects ----

func (s *Service) object(bucketName, key string) (*object, *awsproto.Error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok := s.buckets[bucketName]
	if !ok {
		return nil, noSuchBucket(bucketName)
	}
	o, ok := b.objects[key]
	if !ok {
		return nil, s3err(http.StatusNotFound, "NoSuchKey", "The specified key does not exist.")
	}
	return o, nil
}

func objectHeaders(r *http.Request) http.Header {
	h := http.Header{}
	for _, name := range storedHeaders {
		if v := r.Header.Get(name); v != "" {
			h.Set(name, v)
		}
	}
	for name, v := range r.Header {
		if strings.HasPrefix(strings.ToLower(name), "x-amz-meta-") {
			h[name] = v
		}
	}
	if ce := h.Get("Content-Encoding"); ce != "" {
		// aws-chunked is a transfer detail, not the object's encoding.
		var kept []string
		for _, e := range strings.Split(ce, ",") {
			if e = strings.TrimSpace(e); e != "" && e != "aws-chunked" {
				kept = append(kept, e)
			}
		}
		if len(kept) == 0 {
			h.Del("Content-Encoding")
		} else {
			h.Set("Content-Encoding", strings.Join(kept, ","))
		}
	}
	if h.Get("Content-Type") == "" {
		h.Set("Content-Type", "binary/octet-stream")
	}
	return h
}

func md5ETag(data []byte) string {
	sum := md5.Sum(data)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func (s *Service) putObject(w http.ResponseWriter, r *http.Request, bucketName, key string) *awsproto.Error {
	data, err := awsproto.ReadBody(r)
	if err != nil {
		return s3err(http.StatusBadRequest, "IncompleteBody", err.Error())
	}
	if want := r.Header.Get("Content-Md5"); want != "" {
		sum := md5.Sum(data)
		if base64.StdEncoding.EncodeToString(sum[:]) != want {
			return s3err(http.StatusBadRequest, "BadDigest", "The Content-MD5 you specified did not match what we received.")
		}
	}
	o := &object{key: key, data: data, etag: md5ETag(data), lastModified: time.Now().UTC(), header: objectHeaders(r)}
	if t := r.Header.Get("X-Amz-Tagging"); t != "" {
		o.tagging = taggingFromQuery(t)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.buckets[bucketName]
	if !ok {
		return noSuchBucket(bucketName)
	}
	if r.Header.Get("If-None-Match") == "*" {
		if _, exists := b.objects[key]; exists {
			return s3err(
				http.StatusPreconditionFailed,
				"PreconditionFailed",
				"At least one of the pre-conditions you specified did not hold",
			)
		}
	}
	b.objects[key] = o
	w.Header().Set("ETag", o.etag)
	return nil
}

func (s *Service) copyObject(w http.ResponseWriter, r *http.Request, bucketName, key string) *awsproto.Error {
	src, err := url.PathUnescape(r.Header.Get("X-Amz-Copy-Source"))
	if err != nil {
		return s3err(http.StatusBadRequest, "InvalidArgument", "Invalid copy source")
	}
	src, _, _ = strings.Cut(src, "?versionId=")
	srcBucket, srcKey, _ := strings.Cut(strings.TrimPrefix(src, "/"), "/")
	so, aerr := s.object(srcBucket, srcKey)
	if aerr != nil {
		return aerr
	}
	header := so.header.Clone()
	if strings.EqualFold(r.Header.Get("X-Amz-Metadata-Directive"), "REPLACE") {
		header = objectHeaders(r)
	}
	now := time.Now().UTC()
	s.mu.Lock()
	b, ok := s.buckets[bucketName]
	if !ok {
		s.mu.Unlock()
		return noSuchBucket(bucketName)
	}
	o := &object{key: key, data: so.data, etag: so.etag, lastModified: now, header: header, tagging: so.tagging}
	b.objects[key] = o
	s.mu.Unlock()
	awsproto.WriteXML(w, http.StatusOK, struct {
		XMLName      xml.Name `xml:"CopyObjectResult"`
		XMLNS        string   `xml:"xmlns,attr"`
		LastModified string   `xml:"LastModified"`
		ETag         string   `xml:"ETag"`
	}{XMLNS: xmlns, LastModified: isoTime(now), ETag: o.etag})
	return nil
}

func (s *Service) getObject(w http.ResponseWriter, r *http.Request, bucketName, key string) *awsproto.Error {
	o, err := s.object(bucketName, key)
	if err != nil {
		return err
	}
	if m := r.Header.Get("If-Match"); m != "" && m != o.etag && m != "*" {
		return s3err(
			http.StatusPreconditionFailed,
			"PreconditionFailed",
			"At least one of the pre-conditions you specified did not hold",
		)
	}
	h := w.Header()
	for name, v := range o.header {
		h[name] = v
	}
	q := r.URL.Query()
	for param, header := range map[string]string{"response-content-type": "Content-Type", "response-content-disposition": "Content-Disposition", "response-cache-control": "Cache-Control", "response-content-encoding": "Content-Encoding", "response-content-language": "Content-Language", "response-expires": "Expires"} {
		if v := q.Get(param); v != "" {
			h.Set(header, v)
		}
	}
	h.Set("ETag", o.etag)
	h.Set("Last-Modified", o.lastModified.Format(http.TimeFormat))
	h.Set("Accept-Ranges", "bytes")
	if inm := r.Header.Get("If-None-Match"); inm != "" && (inm == o.etag || inm == "*") {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	if ims, perr := http.ParseTime(
		r.Header.Get("If-Modified-Since"),
	); perr == nil &&
		!o.lastModified.Truncate(time.Second).After(ims) {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	data := o.data
	status := http.StatusOK
	if rng := r.Header.Get("Range"); rng != "" {
		start, end, ok := parseRange(rng, int64(len(data)))
		if !ok {
			h.Set("Content-Range", fmt.Sprintf("bytes */%d", len(data)))
			return s3err(http.StatusRequestedRangeNotSatisfiable, "InvalidRange", "The requested range is not satisfiable")
		}
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		data = data[start : end+1]
		status = http.StatusPartialContent
	} else if strings.EqualFold(r.Header.Get("X-Amz-Checksum-Mode"), "ENABLED") {
		var crc [4]byte
		binary.BigEndian.PutUint32(crc[:], crc32.ChecksumIEEE(o.data))
		h.Set("X-Amz-Checksum-Crc32", base64.StdEncoding.EncodeToString(crc[:]))
	}
	if o.tagging != nil {
		h.Set("X-Amz-Tagging-Count", strconv.Itoa(bytes.Count(o.tagging, []byte("<Tag>"))))
	}
	h.Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
	return nil
}

// parseRange parses a single "bytes=a-b", "bytes=a-" or "bytes=-n" range.
func parseRange(spec string, size int64) (int64, int64, bool) {
	spec, ok := strings.CutPrefix(spec, "bytes=")
	if !ok || strings.Contains(spec, ",") {
		return 0, 0, false
	}
	a, b, _ := strings.Cut(spec, "-")
	var start, end int64
	switch {
	case a == "":
		n, err := strconv.ParseInt(b, 10, 64)
		if err != nil || n <= 0 {
			return 0, 0, false
		}
		start, end = max(size-n, 0), size-1
	default:
		var err error
		if start, err = strconv.ParseInt(a, 10, 64); err != nil {
			return 0, 0, false
		}
		end = size - 1
		if b != "" {
			if end, err = strconv.ParseInt(b, 10, 64); err != nil {
				return 0, 0, false
			}
			end = min(end, size-1)
		}
	}
	if start >= size || start > end {
		return 0, 0, false
	}
	return start, end, true
}

func (s *Service) deleteObjects(w http.ResponseWriter, r *http.Request, bucketName string) *awsproto.Error {
	body, err := awsproto.ReadBody(r)
	if err != nil {
		return s3err(http.StatusBadRequest, "IncompleteBody", err.Error())
	}
	var req struct {
		Quiet   bool `xml:"Quiet"`
		Objects []struct {
			Key string `xml:"Key"`
		} `xml:"Object"`
	}
	if err := xml.Unmarshal(body, &req); err != nil {
		return s3err(http.StatusBadRequest, "MalformedXML", "The XML you provided was not well-formed")
	}
	type deleted struct {
		Key string `xml:"Key"`
	}
	out := struct {
		XMLName xml.Name  `xml:"DeleteResult"`
		XMLNS   string    `xml:"xmlns,attr"`
		Deleted []deleted `xml:"Deleted"`
	}{XMLNS: xmlns}
	s.mu.Lock()
	b, ok := s.buckets[bucketName]
	if !ok {
		s.mu.Unlock()
		return noSuchBucket(bucketName)
	}
	for _, o := range req.Objects {
		delete(b.objects, o.Key)
		if !req.Quiet {
			out.Deleted = append(out.Deleted, deleted{o.Key})
		}
	}
	s.mu.Unlock()
	awsproto.WriteXML(w, http.StatusOK, out)
	return nil
}

// ---- listing ----

func (s *Service) listObjects(w http.ResponseWriter, bucketName string, q url.Values, v2 bool) *awsproto.Error {
	prefix, delimiter := q.Get("prefix"), q.Get("delimiter")
	maxKeys := 1000
	if mk, err := strconv.Atoi(q.Get("max-keys")); err == nil && mk >= 0 {
		maxKeys = min(mk, 1000)
	}
	after := q.Get("marker")
	if v2 {
		after = q.Get("start-after")
		if tok := q.Get("continuation-token"); tok != "" {
			dec, err := base64.RawURLEncoding.DecodeString(tok)
			if err != nil {
				return s3err(http.StatusBadRequest, "InvalidArgument", "The continuation token provided is incorrect")
			}
			after = string(dec)
		}
	}
	urlEncode := q.Get("encoding-type") == "url"
	enc := func(s string) string {
		if urlEncode {
			return url.QueryEscape(s)
		}
		return s
	}

	s.mu.RLock()
	b, ok := s.buckets[bucketName]
	if !ok {
		s.mu.RUnlock()
		return noSuchBucket(bucketName)
	}
	keys := make([]string, 0, len(b.objects))
	for k := range b.objects {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	type contentXML struct {
		Key          string `xml:"Key"`
		LastModified string `xml:"LastModified"`
		ETag         string `xml:"ETag"`
		Size         int    `xml:"Size"`
		StorageClass string `xml:"StorageClass"`
	}
	type prefixXML struct {
		Prefix string `xml:"Prefix"`
	}
	var contents []contentXML
	var prefixes []prefixXML
	seenPrefix := map[string]bool{}
	truncated := false
	last := ""
	for _, k := range keys {
		if k <= after {
			continue
		}
		entry := k
		isPrefix := false
		if delimiter != "" {
			if i := strings.Index(k[len(prefix):], delimiter); i >= 0 {
				entry = k[:len(prefix)+i+len(delimiter)]
				isPrefix = true
				if seenPrefix[entry] {
					continue
				}
				if entry <= after {
					continue
				}
			}
		}
		if len(contents)+len(prefixes) >= maxKeys {
			truncated = true
			break
		}
		if isPrefix {
			seenPrefix[entry] = true
			prefixes = append(prefixes, prefixXML{enc(entry)})
			last = entry
			// skip every remaining key under this prefix by advancing "after"
			after = entry + "\U0010FFFF"
			continue
		}
		o := b.objects[k]
		contents = append(contents, contentXML{enc(k), isoTime(o.lastModified), o.etag, len(o.data), "STANDARD"})
		last = k
	}
	s.mu.RUnlock()

	out := listResult{
		XMLNS: xmlns, Name: bucketName, Prefix: enc(prefix), MaxKeys: maxKeys, IsTruncated: truncated,
		Delimiter: enc(delimiter), Contents: contents, CommonPrefixes: prefixes,
	}
	if urlEncode {
		out.EncodingType = "url"
	}
	if v2 {
		out.KeyCount = new(len(contents) + len(prefixes))
		out.ContinuationToken = q.Get("continuation-token")
		out.StartAfter = enc(q.Get("start-after"))
		if truncated {
			out.NextContinuationToken = base64.RawURLEncoding.EncodeToString([]byte(last))
		}
	} else {
		out.Marker = new(enc(q.Get("marker")))
		if truncated {
			out.NextMarker = enc(last)
		}
	}
	awsproto.WriteXML(w, http.StatusOK, out)
	return nil
}

type listResult struct {
	XMLName               xml.Name `xml:"ListBucketResult"`
	XMLNS                 string   `xml:"xmlns,attr"`
	Name                  string   `xml:"Name"`
	Prefix                string   `xml:"Prefix"`
	Marker                *string  `xml:"Marker"`
	NextMarker            string   `xml:"NextMarker,omitempty"`
	StartAfter            string   `xml:"StartAfter,omitempty"`
	ContinuationToken     string   `xml:"ContinuationToken,omitempty"`
	NextContinuationToken string   `xml:"NextContinuationToken,omitempty"`
	KeyCount              *int     `xml:"KeyCount"`
	MaxKeys               int      `xml:"MaxKeys"`
	Delimiter             string   `xml:"Delimiter,omitempty"`
	EncodingType          string   `xml:"EncodingType,omitempty"`
	IsTruncated           bool     `xml:"IsTruncated"`
	Contents              any      `xml:"Contents"`
	CommonPrefixes        any      `xml:"CommonPrefixes"`
}

func (s *Service) listObjectVersions(w http.ResponseWriter, bucketName string, q url.Values) *awsproto.Error {
	prefix := q.Get("prefix")
	type version struct {
		Key          string `xml:"Key"`
		VersionID    string `xml:"VersionId"`
		IsLatest     bool   `xml:"IsLatest"`
		LastModified string `xml:"LastModified"`
		ETag         string `xml:"ETag"`
		Size         int    `xml:"Size"`
		StorageClass string `xml:"StorageClass"`
	}
	out := struct {
		XMLName     xml.Name  `xml:"ListVersionsResult"`
		XMLNS       string    `xml:"xmlns,attr"`
		Name        string    `xml:"Name"`
		Prefix      string    `xml:"Prefix"`
		MaxKeys     int       `xml:"MaxKeys"`
		IsTruncated bool      `xml:"IsTruncated"`
		Versions    []version `xml:"Version"`
	}{XMLNS: xmlns, Name: bucketName, Prefix: prefix, MaxKeys: 1000}
	s.mu.RLock()
	b, ok := s.buckets[bucketName]
	if !ok {
		s.mu.RUnlock()
		return noSuchBucket(bucketName)
	}
	for k, o := range b.objects {
		if strings.HasPrefix(k, prefix) {
			out.Versions = append(
				out.Versions,
				version{k, "null", true, isoTime(o.lastModified), o.etag, len(o.data), "STANDARD"},
			)
		}
	}
	s.mu.RUnlock()
	sort.Slice(out.Versions, func(i, j int) bool { return out.Versions[i].Key < out.Versions[j].Key })
	awsproto.WriteXML(w, http.StatusOK, out)
	return nil
}

// ---- tagging ----

type tagSet struct {
	XMLName xml.Name `xml:"Tagging"`
	XMLNS   string   `xml:"xmlns,attr,omitempty"`
	Tags    []struct {
		Key   string `xml:"Key"`
		Value string `xml:"Value"`
	} `xml:"TagSet>Tag"`
}

func taggingFromQuery(q string) []byte {
	vals, _ := url.ParseQuery(q)
	ts := tagSet{XMLNS: xmlns}
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		ts.Tags = append(ts.Tags, struct {
			Key   string `xml:"Key"`
			Value string `xml:"Value"`
		}{k, vals.Get(k)})
	}
	b, _ := xml.Marshal(ts)
	return b
}

func (s *Service) putObjectTagging(r *http.Request, bucketName, key string) *awsproto.Error {
	body, err := awsproto.ReadBody(r)
	if err != nil {
		return s3err(http.StatusBadRequest, "IncompleteBody", err.Error())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.buckets[bucketName]
	if !ok {
		return noSuchBucket(bucketName)
	}
	o, ok := b.objects[key]
	if !ok {
		return s3err(http.StatusNotFound, "NoSuchKey", "The specified key does not exist.")
	}
	o.tagging = body
	return nil
}

func (s *Service) getObjectTagging(w http.ResponseWriter, bucketName, key string) *awsproto.Error {
	o, err := s.object(bucketName, key)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/xml")
	if o.tagging == nil {
		_, _ = w.Write([]byte(xml.Header + `<Tagging xmlns="` + xmlns + `"><TagSet></TagSet></Tagging>`))
		return nil
	}
	_, _ = w.Write(o.tagging)
	return nil
}

// ---- multipart uploads ----

func (s *Service) createUpload(w http.ResponseWriter, r *http.Request, bucketName, key string) *awsproto.Error {
	u := &upload{
		key:     key,
		id:      awsproto.RandomString(32, "abcdefghijklmnopqrstuvwxyz0123456789"),
		header:  objectHeaders(r),
		created: time.Now().UTC(),
		parts:   map[int]*part{},
	}
	s.mu.Lock()
	b, ok := s.buckets[bucketName]
	if !ok {
		s.mu.Unlock()
		return noSuchBucket(bucketName)
	}
	b.uploads[u.id] = u
	s.mu.Unlock()
	awsproto.WriteXML(w, http.StatusOK, struct {
		XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
		XMLNS    string   `xml:"xmlns,attr"`
		Bucket   string   `xml:"Bucket"`
		Key      string   `xml:"Key"`
		UploadID string   `xml:"UploadId"`
	}{XMLNS: xmlns, Bucket: bucketName, Key: key, UploadID: u.id})
	return nil
}

func (s *Service) findUpload(bucketName, id string) (*upload, *awsproto.Error) {
	b, ok := s.buckets[bucketName]
	if !ok {
		return nil, noSuchBucket(bucketName)
	}
	u, ok := b.uploads[id]
	if !ok {
		return nil, s3err(http.StatusNotFound, "NoSuchUpload", "The specified upload does not exist.")
	}
	return u, nil
}

func (s *Service) uploadPart(
	w http.ResponseWriter,
	r *http.Request,
	bucketName string,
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
	var data []byte
	if src := r.Header.Get("X-Amz-Copy-Source"); src != "" {
		src, _ = url.PathUnescape(src)
		srcBucket, srcKey, _ := strings.Cut(strings.TrimPrefix(src, "/"), "/")
		so, aerr := s.object(srcBucket, srcKey)
		if aerr != nil {
			return aerr
		}
		data = so.data
		if rng := r.Header.Get("X-Amz-Copy-Source-Range"); rng != "" {
			start, end, ok := parseRange(rng, int64(len(data)))
			if !ok {
				return s3err(http.StatusRequestedRangeNotSatisfiable, "InvalidRange", "The requested range is not satisfiable")
			}
			data = data[start : end+1]
		}
	} else if data, err = awsproto.ReadBody(r); err != nil {
		return s3err(http.StatusBadRequest, "IncompleteBody", err.Error())
	}
	p := &part{data: data, etag: md5ETag(data)}
	s.mu.Lock()
	u, aerr := s.findUpload(bucketName, q.Get("uploadId"))
	if aerr == nil {
		u.parts[n] = p
	}
	s.mu.Unlock()
	if aerr != nil {
		return aerr
	}
	if r.Header.Get("X-Amz-Copy-Source") != "" {
		awsproto.WriteXML(w, http.StatusOK, struct {
			XMLName      xml.Name `xml:"CopyPartResult"`
			LastModified string   `xml:"LastModified"`
			ETag         string   `xml:"ETag"`
		}{LastModified: isoTime(time.Now()), ETag: p.etag})
		return nil
	}
	w.Header().Set("ETag", p.etag)
	return nil
}

func (s *Service) completeUpload(w http.ResponseWriter, r *http.Request, bucketName, key, id string) *awsproto.Error {
	body, err := awsproto.ReadBody(r)
	if err != nil {
		return s3err(http.StatusBadRequest, "IncompleteBody", err.Error())
	}
	var req struct {
		Parts []struct {
			PartNumber int    `xml:"PartNumber"`
			ETag       string `xml:"ETag"`
		} `xml:"Part"`
	}
	if err := xml.Unmarshal(body, &req); err != nil {
		return s3err(http.StatusBadRequest, "MalformedXML", "The XML you provided was not well-formed")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u, aerr := s.findUpload(bucketName, id)
	if aerr != nil {
		return aerr
	}
	var data bytes.Buffer
	var sums []byte
	prev := 0
	for _, p := range req.Parts {
		stored, ok := u.parts[p.PartNumber]
		if !ok || (p.ETag != "" && strings.Trim(p.ETag, `"`) != strings.Trim(stored.etag, `"`)) {
			return s3err(http.StatusBadRequest, "InvalidPart", "One or more of the specified parts could not be found.")
		}
		if p.PartNumber <= prev {
			return s3err(http.StatusBadRequest, "InvalidPartOrder", "The list of parts was not in ascending order.")
		}
		prev = p.PartNumber
		data.Write(stored.data)
		raw, _ := hex.DecodeString(strings.Trim(stored.etag, `"`))
		sums = append(sums, raw...)
	}
	sum := md5.Sum(sums)
	etag := fmt.Sprintf(`"%s-%d"`, hex.EncodeToString(sum[:]), len(req.Parts))
	b := s.buckets[bucketName]
	b.objects[key] = &object{key: key, data: data.Bytes(), etag: etag, lastModified: time.Now().UTC(), header: u.header}
	delete(b.uploads, id)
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

func (s *Service) abortUpload(w http.ResponseWriter, bucketName, id string) *awsproto.Error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.findUpload(bucketName, id); err != nil {
		return err
	}
	delete(s.buckets[bucketName].uploads, id)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Service) listParts(w http.ResponseWriter, bucketName, key, id string) *awsproto.Error {
	type partXML struct {
		PartNumber   int    `xml:"PartNumber"`
		ETag         string `xml:"ETag"`
		Size         int    `xml:"Size"`
		LastModified string `xml:"LastModified"`
	}
	out := struct {
		XMLName     xml.Name  `xml:"ListPartsResult"`
		XMLNS       string    `xml:"xmlns,attr"`
		Bucket      string    `xml:"Bucket"`
		Key         string    `xml:"Key"`
		UploadID    string    `xml:"UploadId"`
		IsTruncated bool      `xml:"IsTruncated"`
		Parts       []partXML `xml:"Part"`
	}{XMLNS: xmlns, Bucket: bucketName, Key: key, UploadID: id}
	s.mu.RLock()
	u, err := s.findUpload(bucketName, id)
	if err == nil {
		for n, p := range u.parts {
			out.Parts = append(out.Parts, partXML{n, p.etag, len(p.data), isoTime(u.created)})
		}
	}
	s.mu.RUnlock()
	if err != nil {
		return err
	}
	sort.Slice(out.Parts, func(i, j int) bool { return out.Parts[i].PartNumber < out.Parts[j].PartNumber })
	awsproto.WriteXML(w, http.StatusOK, out)
	return nil
}

func (s *Service) listUploads(w http.ResponseWriter, bucketName string) *awsproto.Error {
	type uploadXML struct {
		Key       string `xml:"Key"`
		UploadID  string `xml:"UploadId"`
		Initiated string `xml:"Initiated"`
	}
	out := struct {
		XMLName     xml.Name    `xml:"ListMultipartUploadsResult"`
		XMLNS       string      `xml:"xmlns,attr"`
		Bucket      string      `xml:"Bucket"`
		IsTruncated bool        `xml:"IsTruncated"`
		Uploads     []uploadXML `xml:"Upload"`
	}{XMLNS: xmlns, Bucket: bucketName}
	s.mu.RLock()
	b, ok := s.buckets[bucketName]
	if ok {
		for _, u := range b.uploads {
			out.Uploads = append(out.Uploads, uploadXML{u.key, u.id, isoTime(u.created)})
		}
	}
	s.mu.RUnlock()
	if !ok {
		return noSuchBucket(bucketName)
	}
	awsproto.WriteXML(w, http.StatusOK, out)
	return nil
}

func isoTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
