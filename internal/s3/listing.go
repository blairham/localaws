// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"encoding/base64"
	"encoding/xml"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

// maxKeysOf is a request's max-keys, at most 1000.
func maxKeysOf(q url.Values, name string) int {
	n := 1000
	if mk, err := strconv.Atoi(q.Get(name)); err == nil && mk >= 0 {
		n = min(mk, 1000)
	}
	return n
}

func encoder(q url.Values) func(string) string {
	if q.Get("encoding-type") != urlEncoding {
		return func(s string) string { return s }
	}
	return func(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }
}

// encodingType is the EncodingType a listing echoes.
func encodingType(q url.Values) string {
	if q.Get("encoding-type") == urlEncoding {
		return urlEncoding
	}
	return ""
}

// listStart is the key a ListObjects page starts after: marker (v1), or
// start-after or the continuation token (v2).
func listStart(q url.Values, v2 bool) (string, *awsproto.Error) {
	if !v2 {
		return q.Get("marker"), nil
	}
	tok := q.Get("continuation-token")
	if tok == "" {
		return q.Get("start-after"), nil
	}
	dec, err := base64.RawURLEncoding.DecodeString(tok)
	if err != nil {
		return "", s3err(http.StatusBadRequest, "InvalidArgument", "The continuation token provided is incorrect")
	}
	return string(dec), nil
}

// liveKeys is the sorted keys under prefix whose current version is an
// object, not a delete marker. Called with s.mu held.
func (b *bucket) liveKeys(prefix string) []string {
	keys := make([]string, 0, len(b.keys))
	for k, ko := range b.keys {
		if cur := ko.current(); cur != nil && !cur.DeleteMarker && strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

// keyPage is one page of a listing: its objects and common prefixes, and
// the last entry it holds.
type keyPage struct {
	last      string
	objects   []string
	prefixes  []string
	truncated bool
}

// pageKeys cuts one page of at most maxKeys entries from sorted keys,
// starting after after, rolling keys up into common prefixes.
func pageKeys(keys []string, after, prefix, delimiter string, maxKeys int) keyPage {
	var p keyPage
	for _, k := range keys {
		if k <= after {
			continue
		}
		entry, isPrefix := commonPrefix(k, prefix, delimiter)
		if isPrefix && entry <= after {
			continue
		}
		if len(p.objects)+len(p.prefixes) >= maxKeys {
			p.truncated = true
			break
		}
		p.last = entry
		if isPrefix {
			p.prefixes = append(p.prefixes, entry)
			// skip every remaining key under this prefix by advancing "after"
			after = entry + "\U0010FFFF"
			continue
		}
		p.objects = append(p.objects, k)
	}
	return p
}

type prefixXML struct {
	Prefix string `xml:"Prefix"`
}

type contentXML struct {
	Key          string `xml:"Key"`
	LastModified string `xml:"LastModified"`
	ETag         string `xml:"ETag"`
	StorageClass string `xml:"StorageClass"`
	Size         int64  `xml:"Size"`
}

func (s *Service) listObjects(w http.ResponseWriter, bucketName string, q url.Values, v2 bool) *awsproto.Error {
	prefix, delimiter := q.Get("prefix"), q.Get("delimiter")
	maxKeys := maxKeysOf(q, "max-keys")
	after, aerr := listStart(q, v2)
	if aerr != nil {
		return aerr
	}
	enc := encoder(q)

	s.mu.RLock()
	b, ok := s.buckets[bucketName]
	if !ok {
		s.mu.RUnlock()
		return noSuchBucket(bucketName)
	}
	page := pageKeys(b.liveKeys(prefix), after, prefix, delimiter, maxKeys)
	contents := make([]contentXML, 0, len(page.objects))
	for _, k := range page.objects {
		v := b.keys[k].current()
		contents = append(contents, contentXML{
			Key: enc(k), LastModified: isoTime(v.LastModified), ETag: v.ETag, Size: v.Size, StorageClass: storageClass(v),
		})
	}
	s.mu.RUnlock()
	prefixes := make([]prefixXML, 0, len(page.prefixes))
	for _, p := range page.prefixes {
		prefixes = append(prefixes, prefixXML{Prefix: enc(p)})
	}
	truncated, last := page.truncated, page.last

	out := listResult{
		XMLNS: xmlns, Name: bucketName, Prefix: enc(prefix), MaxKeys: maxKeys, IsTruncated: truncated,
		Delimiter: enc(delimiter), Contents: contents, CommonPrefixes: prefixes, EncodingType: encodingType(q),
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

// commonPrefix is the common prefix a key rolls up into under a delimiter.
func commonPrefix(key, prefix, delimiter string) (string, bool) {
	if delimiter == "" {
		return key, false
	}
	if i := strings.Index(key[len(prefix):], delimiter); i >= 0 {
		return key[:len(prefix)+i+len(delimiter)], true
	}
	return key, false
}

func storageClass(v *version) string {
	if sc := v.Header.Get("X-Amz-Storage-Class"); sc != "" {
		return sc
	}
	return standardClass
}

type listResult struct {
	CommonPrefixes        any      `xml:"CommonPrefixes"`
	Contents              any      `xml:"Contents"`
	KeyCount              *int     `xml:"KeyCount"`
	Marker                *string  `xml:"Marker"`
	XMLName               xml.Name `xml:"ListBucketResult"`
	NextContinuationToken string   `xml:"NextContinuationToken,omitempty"`
	StartAfter            string   `xml:"StartAfter,omitempty"`
	ContinuationToken     string   `xml:"ContinuationToken,omitempty"`
	NextMarker            string   `xml:"NextMarker,omitempty"`
	Prefix                string   `xml:"Prefix"`
	Delimiter             string   `xml:"Delimiter,omitempty"`
	EncodingType          string   `xml:"EncodingType,omitempty"`
	Name                  string   `xml:"Name"`
	XMLNS                 string   `xml:"xmlns,attr"`
	MaxKeys               int      `xml:"MaxKeys"`
	IsTruncated           bool     `xml:"IsTruncated"`
}

type versionXML struct {
	Size         *int64    `xml:"Size,omitempty"`
	Owner        *ownerXML `xml:"Owner,omitempty"`
	XMLName      xml.Name
	Key          string `xml:"Key"`
	VersionID    string `xml:"VersionId"`
	LastModified string `xml:"LastModified"`
	ETag         string `xml:"ETag,omitempty"`
	StorageClass string `xml:"StorageClass,omitempty"`
	IsLatest     bool   `xml:"IsLatest"`
}

type ownerXML struct {
	ID          string `xml:"ID"`
	DisplayName string `xml:"DisplayName"`
}

// listObjectVersions answers ListObjectVersions: every version and delete
// marker, by key and then newest first, paged by key-marker and
// version-id-marker.
func (s *Service) listObjectVersions(w http.ResponseWriter, bucketName string, q url.Values) *awsproto.Error {
	prefix, delimiter := q.Get("prefix"), q.Get("delimiter")
	maxKeys := maxKeysOf(q, "max-keys")
	keyMarker, versionMarker := q.Get("key-marker"), q.Get("version-id-marker")
	enc := encoder(q)
	out := struct {
		XMLName             xml.Name `xml:"ListVersionsResult"`
		NextKeyMarker       string   `xml:"NextKeyMarker,omitempty"`
		Name                string   `xml:"Name"`
		Prefix              string   `xml:"Prefix"`
		KeyMarker           string   `xml:"KeyMarker"`
		VersionIDMarker     string   `xml:"VersionIdMarker"`
		XMLNS               string   `xml:"xmlns,attr"`
		NextVersionIDMarker string   `xml:"NextVersionIdMarker,omitempty"`
		Delimiter           string   `xml:"Delimiter,omitempty"`
		EncodingType        string   `xml:"EncodingType,omitempty"`
		Entries             []versionXML
		CommonPrefixes      []prefixXML `xml:"CommonPrefixes"`
		MaxKeys             int         `xml:"MaxKeys"`
		IsTruncated         bool        `xml:"IsTruncated"`
	}{
		XMLNS: xmlns, Name: bucketName, Prefix: enc(prefix), KeyMarker: enc(keyMarker), VersionIDMarker: versionMarker,
		MaxKeys: maxKeys, Delimiter: enc(delimiter), EncodingType: encodingType(q),
	}
	s.mu.RLock()
	b, ok := s.buckets[bucketName]
	if !ok {
		s.mu.RUnlock()
		return noSuchBucket(bucketName)
	}
	owner := &ownerXML{ID: ownerID, DisplayName: "localaws"}
	for i, it := range b.versionItems(prefix, delimiter, keyMarker, versionMarker) {
		if i >= maxKeys {
			out.IsTruncated = true
			break
		}
		if it.v == nil {
			out.CommonPrefixes = append(out.CommonPrefixes, prefixXML{Prefix: enc(it.key)})
			out.NextKeyMarker, out.NextVersionIDMarker = enc(it.key), ""
			continue
		}
		v := it.v
		e := versionXML{
			XMLName: xml.Name{Local: "Version"}, Key: enc(it.key), VersionID: v.ID, IsLatest: it.latest,
			LastModified: isoTime(v.LastModified), Owner: owner,
		}
		if v.DeleteMarker {
			e.XMLName.Local = "DeleteMarker"
		} else {
			e.ETag, e.Size, e.StorageClass = v.ETag, new(v.Size), storageClass(v)
		}
		out.Entries = append(out.Entries, e)
		out.NextKeyMarker, out.NextVersionIDMarker = enc(it.key), v.ID
	}
	s.mu.RUnlock()
	if !out.IsTruncated {
		out.NextKeyMarker, out.NextVersionIDMarker = "", ""
	}
	awsproto.WriteXML(w, http.StatusOK, out)
	return nil
}

// versionItem is one entry of a ListObjectVersions listing: a version (or
// delete marker) of key, or, with v nil, the common prefix key.
type versionItem struct {
	v      *version
	key    string
	latest bool
}

// versionItems lists every version and common prefix under prefix after
// the markers, by key and then newest first. Called with s.mu held.
func (b *bucket) versionItems(prefix, delimiter, keyMarker, versionMarker string) []versionItem {
	keys := make([]string, 0, len(b.keys))
	for k := range b.keys {
		if strings.HasPrefix(k, prefix) && k >= keyMarker {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var items []versionItem
	seenPrefix := map[string]bool{}
	for _, k := range keys {
		if entry, isPrefix := commonPrefix(k, prefix, delimiter); isPrefix {
			if !seenPrefix[entry] && entry > keyMarker {
				seenPrefix[entry] = true
				items = append(items, versionItem{key: entry})
			}
			continue
		}
		items = append(items, keyVersions(k, b.keys[k].Versions, k == keyMarker, versionMarker)...)
	}
	return items
}

// keyVersions lists a key's versions newest first. At the key marker it
// starts after versionMarker, or skips the key when there is none
// (key-marker alone means "after this key").
func keyVersions(k string, vs []*version, atMarker bool, versionMarker string) []versionItem {
	if atMarker && versionMarker == "" {
		return nil
	}
	skipping := atMarker
	items := make([]versionItem, 0, len(vs))
	for i := len(vs) - 1; i >= 0; i-- {
		if skipping {
			skipping = vs[i].ID != versionMarker
			continue
		}
		items = append(items, versionItem{key: k, v: vs[i], latest: i == len(vs)-1})
	}
	return items
}
