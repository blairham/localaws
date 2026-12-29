// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package s3 emulates Amazon S3's REST API: buckets, objects and their
// versions, listing (v1 and v2, prefixes and delimiters, versions), batch
// delete, copy, ranged and conditional reads, multipart uploads, tagging,
// checksums, and bucket subresources (policy, cors, ...) stored as the
// documents they were put as.
//
// State lives in memory, or with Options.DataDir on disk, where it survives
// a restart (store.go). Requests are served unauthenticated, or with
// Options.Auth only when signed by a known key whose policy allows them
// (auth.go).
package s3

import (
	"bytes"
	"crypto/md5" //nolint:gosec // S3's ETag is an MD5 by definition
	"encoding/hex"
	"encoding/xml"
	"fmt"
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

const (
	// nullVersion is the ID of the one version a key of an unversioned (or
	// suspended) bucket holds.
	nullVersion = "null"
	// standardClass is the storage class of everything stored here.
	standardClass = "STANDARD"
	// urlEncoding is the encoding-type value that URL-encodes listed keys.
	urlEncoding = "url"
	// policySub is the bucket policy subresource, the one answered in JSON.
	policySub = "policy"
	// versioningSub is the bucket versioning subresource, the one kept in
	// the bucket's own state.
	versioningSub = "versioning"
)

// Options configure a Service.
type Options struct {
	Auth    Authenticator
	Now     func() time.Time
	DataDir string
}

// Service is the S3 emulator.
type Service struct {
	mu      sync.RWMutex
	buckets map[string]*bucket
	store   store
	auth    Authenticator
	clock   func() time.Time
}

type bucket struct {
	name    string
	region  string
	created time.Time
	// versioning is "", "Enabled" or "Suspended".
	versioning   string
	subresources map[string][]byte
	keys         map[string]*objectKey
	uploads      map[string]*upload
}

func newBucket(name, region string, created time.Time) *bucket {
	return &bucket{
		name: name, region: region, created: created,
		subresources: map[string][]byte{}, keys: map[string]*objectKey{}, uploads: map[string]*upload{},
	}
}

// objectKey is a key and its versions, oldest first: the last is current.
// A bucket that never had versioning holds at most one, with ID "null".
type objectKey struct {
	Key      string     `json:"key"`
	Versions []*version `json:"versions"`
}

func (k *objectKey) current() *version {
	if k == nil || len(k.Versions) == 0 {
		return nil
	}
	return k.Versions[len(k.Versions)-1]
}

func (k *objectKey) find(id string) (int, *version) {
	for i, v := range k.Versions {
		if v.ID == id {
			return i, v
		}
	}
	return -1, nil
}

type version struct {
	LastModified      time.Time   `json:"lastModified"`
	Header            http.Header `json:"header,omitempty"`
	ID                string      `json:"id"`
	Blob              string      `json:"blob,omitempty"`
	ETag              string      `json:"etag,omitempty"`
	ChecksumAlgorithm string      `json:"checksumAlgorithm,omitempty"`
	Checksum          string      `json:"checksum,omitempty"`
	Tagging           []byte      `json:"tagging,omitempty"`
	Parts             []int64     `json:"parts,omitempty"`
	Size              int64       `json:"size"`
	DeleteMarker      bool        `json:"deleteMarker,omitempty"`
}

// partRange is the byte range of part n (from 1) of a version, and how many
// parts it has: a single-part object is its own part 1.
func (v *version) partRange(n int) (start, end int64, count int, ok bool) {
	sizes := v.Parts
	if len(sizes) == 0 {
		sizes = []int64{v.Size}
	}
	if n < 1 || n > len(sizes) {
		return 0, 0, len(sizes), false
	}
	for _, sz := range sizes[:n-1] {
		start += sz
	}
	return start, start + sizes[n-1] - 1, len(sizes), true
}

type upload struct {
	ID      string        `json:"id"`
	Key     string        `json:"key"`
	Header  http.Header   `json:"header"`
	Tagging []byte        `json:"tagging,omitempty"`
	Created time.Time     `json:"created"`
	Parts   map[int]*part `json:"parts"`
}

type part struct {
	Blob         string    `json:"blob"`
	Size         int64     `json:"size"`
	ETag         string    `json:"etag"`
	LastModified time.Time `json:"lastModified"`
}

// New returns an empty S3 emulator in memory, serving every request.
func New() *Service {
	s, _ := Open(Options{}) //nolint:errcheck // an in-memory store cannot fail to open
	return s
}

// Open returns an S3 emulator with the options, holding what its data
// directory already holds.
func Open(o Options) (*Service, error) {
	s := &Service{auth: o.Auth, clock: o.Now}
	if s.clock == nil {
		s.clock = time.Now
	}
	if o.DataDir == "" {
		s.store = newMemStore()
	} else {
		d, err := openDiskStore(o.DataDir)
		if err != nil {
			return nil, fmt.Errorf("s3 data directory: %w", err)
		}
		s.store = d
	}
	buckets, err := s.store.load()
	if err != nil {
		return nil, err
	}
	s.buckets = buckets
	return s, nil
}

// Discard deletes everything the service holds, on disk too: a reset.
func (s *Service) Discard() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buckets = map[string]*bucket{}
	return s.store.wipe()
}

func (s *Service) now() time.Time { return s.clock().UTC() }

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
	// Accepted and returned; nothing is encrypted.
	"X-Amz-Server-Side-Encryption",
	"X-Amz-Server-Side-Encryption-Aws-Kms-Key-Id",
	"X-Amz-Server-Side-Encryption-Bucket-Key-Enabled",
}

// bucketSubresources are stored as put; the value is what GET answers before any PUT
// (a document, or "!Code" for an error with that code). Versioning is
// parsed (see putVersioning), the rest are kept as documents.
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

func internalErr(err error) *awsproto.Error {
	return s3err(http.StatusInternalServerError, "InternalError", "We encountered an internal error: "+err.Error())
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

func noSuchKey() *awsproto.Error {
	return s3err(http.StatusNotFound, "NoSuchKey", "The specified key does not exist.")
}

func methodNotAllowed() *awsproto.Error {
	return s3err(
		http.StatusMethodNotAllowed,
		"MethodNotAllowed",
		"The specified method is not allowed against this resource.",
	)
}

func preconditionFailed() *awsproto.Error {
	return s3err(
		http.StatusPreconditionFailed,
		"PreconditionFailed",
		"At least one of the pre-conditions you specified did not hold",
	)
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
	r, err := s.authenticate(r, bucketName, key, q)
	if err == nil {
		switch {
		case bucketName == "":
			if r.Method != http.MethodGet {
				err = methodNotAllowed()
				break
			}
			awsproto.SetOperation(r, "ListBuckets")
			err = s.listBuckets(w)
		case key == "":
			err = s.serveBucket(w, r, bucketName, q)
		default:
			err = s.serveObject(w, r, bucketName, key, q)
		}
	}
	if err != nil {
		writeErr(w, r, err, resource)
	}
}

// payload reads a request's body, checking what readPayload checks and,
// for a body signed chunk by chunk, the chunk signatures.
func payload(r *http.Request) (*Payload, *awsproto.Error) {
	p, aerr := readPayload(r)
	if aerr != nil {
		return nil, aerr
	}
	switch r.Header.Get("X-Amz-Content-Sha256") {
	case streamingSigned, streamingSignedTrail:
		if pr := principal(r); pr != nil {
			if err := pr.VerifyChunks(r, p); err != nil {
				return nil, authErr(err)
			}
		}
	}
	return p, nil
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
			return s.listUploads(w, name, q)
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
	return methodNotAllowed()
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

func (s *Service) putObjectRoute(
	w http.ResponseWriter,
	r *http.Request,
	bucketName, key string,
	q url.Values,
) *awsproto.Error {
	switch {
	case q.Has("uploadId"):
		if r.Header.Get("X-Amz-Copy-Source") != "" {
			awsproto.SetOperation(r, "UploadPartCopy")
		} else {
			awsproto.SetOperation(r, "UploadPart")
		}
		return s.uploadPart(w, r, bucketName, key, q)
	case q.Has("tagging"):
		awsproto.SetOperation(r, "PutObjectTagging")
		return s.putObjectTagging(w, r, bucketName, key, q.Get("versionId"))
	case q.Has("acl"):
		awsproto.SetOperation(r, "PutObjectAcl")
		_, _, err := s.objectVersion(bucketName, key, q.Get("versionId"))
		return err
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
		return s.listParts(w, bucketName, key, q)
	case q.Has("tagging"):
		awsproto.SetOperation(r, "GetObjectTagging")
		return s.getObjectTagging(w, bucketName, key, q.Get("versionId"))
	case q.Has("acl"):
		awsproto.SetOperation(r, "GetObjectAcl")
		_, _, err := s.objectVersion(bucketName, key, q.Get("versionId"))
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
	return s.getObject(w, r, bucketName, key, q)
}

func (s *Service) deleteObjectRoute(
	w http.ResponseWriter,
	r *http.Request,
	bucketName, key string,
	q url.Values,
) *awsproto.Error {
	switch {
	case q.Has("uploadId"):
		awsproto.SetOperation(r, "AbortMultipartUpload")
		return s.abortUpload(w, bucketName, q.Get("uploadId"))
	case q.Has("tagging"):
		awsproto.SetOperation(r, "DeleteObjectTagging")
		return s.deleteObjectTagging(w, bucketName, key, q.Get("versionId"))
	}
	awsproto.SetOperation(r, "DeleteObject")
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.buckets[bucketName]
	if !ok {
		return noSuchBucket(bucketName)
	}
	res, err := s.deleteKey(b, key, q.Get("versionId"))
	if err != nil {
		return err
	}
	res.setHeaders(w)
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
	if !bucketNameRE.MatchString(name) || strings.Contains(name, "..") {
		return s3err(http.StatusBadRequest, "InvalidBucketName", "The specified bucket is not valid.")
	}
	region := awsproto.Region(r)
	p, aerr := payload(r)
	if aerr != nil {
		return aerr
	}
	var cfg struct {
		LocationConstraint string `xml:"LocationConstraint"`
	}
	if len(bytes.TrimSpace(p.Data)) > 0 && xml.Unmarshal(p.Data, &cfg) == nil && cfg.LocationConstraint != "" {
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
	b := newBucket(name, region, s.now())
	if err := s.store.saveBucket(b); err != nil {
		return internalErr(err)
	}
	s.buckets[name] = b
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
	if len(b.keys) > 0 {
		return s3err(http.StatusConflict, "BucketNotEmpty", "The bucket you tried to delete is not empty")
	}
	if err := s.store.removeBucket(name); err != nil {
		return internalErr(err)
	}
	for _, u := range b.uploads {
		for _, p := range u.Parts {
			s.store.removeBlob(p.Blob)
		}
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
		out.Buckets = append(out.Buckets, bucketXML{Name: b.name, CreationDate: isoTime(b.created), BucketRegion: b.region})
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
		p, aerr := payload(r)
		if aerr != nil {
			return aerr
		}
		var status string
		if sub == versioningSub {
			var cfg struct {
				Status string `xml:"Status"`
			}
			if err := xml.Unmarshal(p.Data, &cfg); err != nil ||
				(cfg.Status != "Enabled" && cfg.Status != "Suspended") {
				return s3err(http.StatusBadRequest, "MalformedXML", "The XML you provided was not well-formed")
			}
			status = cfg.Status
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		b, ok := s.buckets[name]
		if !ok {
			return noSuchBucket(name)
		}
		if sub == versioningSub {
			b.versioning = status
		} else {
			b.subresources[sub] = p.Data
		}
		if err := s.store.saveBucket(b); err != nil {
			return internalErr(err)
		}
		if sub == policySub {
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
		if err := s.store.saveBucket(b); err != nil {
			return internalErr(err)
		}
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
		if sub == versioningSub {
			w.Header().Set("Content-Type", "application/xml")
			status := ""
			if b.versioning != "" {
				status = "<Status>" + b.versioning + "</Status>"
			}
			send(
				w,
				fmt.Appendf(nil, `%s<VersioningConfiguration xmlns="%s">%s</VersioningConfiguration>`, xml.Header, xmlns, status),
			)
			return nil
		}
		if doc, ok := b.subresources[sub]; ok {
			if sub == policySub {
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
	return methodNotAllowed()
}

// ---- objects ----

// objectVersion finds a key's current version, or the one with versionID;
// a delete marker is an error (NoSuchKey current, MethodNotAllowed by id),
// with its headers set on the error for the caller to send.
func (s *Service) objectVersion(bucketName, key, versionID string) (*bucket, *version, *awsproto.Error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.objectVersionLocked(bucketName, key, versionID)
}

func (s *Service) objectVersionLocked(bucketName, key, versionID string) (*bucket, *version, *awsproto.Error) {
	b, ok := s.buckets[bucketName]
	if !ok {
		return nil, nil, noSuchBucket(bucketName)
	}
	k := b.keys[key]
	if versionID == "" {
		v := k.current()
		if v == nil {
			return b, nil, noSuchKey()
		}
		if v.DeleteMarker {
			return b, v, noSuchKey()
		}
		return b, v, nil
	}
	if k == nil {
		return b, nil, noSuchVersion()
	}
	_, v := k.find(versionID)
	if v == nil {
		return b, nil, noSuchVersion()
	}
	if v.DeleteMarker {
		return b, v, methodNotAllowed()
	}
	return b, v, nil
}

func noSuchVersion() *awsproto.Error {
	return s3err(http.StatusNotFound, "NoSuchVersion", "The specified version does not exist.")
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
		for e := range strings.SplitSeq(ce, ",") {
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

// commitResult is what a write did to a key's versions, for its response headers.
type commitResult struct {
	versionID    string // empty when the bucket never had versioning
	deleteMarker bool
}

func (c commitResult) setHeaders(w http.ResponseWriter) {
	if c.versionID != "" {
		w.Header().Set("X-Amz-Version-Id", c.versionID)
	}
	if c.deleteMarker {
		w.Header().Set("X-Amz-Delete-Marker", "true")
	}
}

// newVersionID is a fresh object version id.
func newVersionID() string {
	return awsproto.RandomString(32, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._")
}

// addVersion makes v the key's current version, as the bucket's versioning
// has it: Enabled keeps every version under a new id; otherwise v is the
// "null" version and replaces the one there was. It persists the key and
// drops the blobs nothing refers to any more. Called with s.mu held.
func (s *Service) addVersion(b *bucket, key string, v *version) (commitResult, *awsproto.Error) {
	k := b.keys[key]
	if k == nil {
		k = &objectKey{Key: key}
	}
	var dropped []*version
	next := k.Versions
	if b.versioning == "Enabled" {
		v.ID = newVersionID()
	} else {
		v.ID = nullVersion
		next = nil
		for _, old := range k.Versions {
			if old.ID == nullVersion {
				dropped = append(dropped, old)
			} else {
				next = append(next, old)
			}
		}
	}
	saved := &objectKey{Key: key, Versions: append(next[:len(next):len(next)], v)}
	if err := s.store.saveKey(b.name, saved); err != nil {
		return commitResult{}, internalErr(err)
	}
	b.keys[key] = saved
	for _, old := range dropped {
		s.store.removeBlob(old.Blob)
	}
	res := commitResult{deleteMarker: v.DeleteMarker}
	if b.versioning != "" {
		res.versionID = v.ID
	}
	return res, nil
}

// deleteKey deletes a key as DeleteObject does: a version by id for good;
// otherwise, in a versioned bucket, by a delete marker. Called with s.mu held.
func (s *Service) deleteKey(b *bucket, key, versionID string) (commitResult, *awsproto.Error) {
	k := b.keys[key]
	if versionID != "" {
		if k == nil {
			return commitResult{versionID: versionID}, nil
		}
		i, v := k.find(versionID)
		if v == nil {
			return commitResult{versionID: versionID}, nil
		}
		saved := &objectKey{Key: key, Versions: append(append([]*version{}, k.Versions[:i]...), k.Versions[i+1:]...)}
		if err := s.saveKey(b, saved); err != nil {
			return commitResult{}, err
		}
		s.store.removeBlob(v.Blob)
		return commitResult{versionID: versionID, deleteMarker: v.DeleteMarker}, nil
	}
	if b.versioning == "" {
		if k == nil {
			return commitResult{}, nil
		}
		if err := s.saveKey(b, &objectKey{Key: key}); err != nil {
			return commitResult{}, err
		}
		for _, v := range k.Versions {
			s.store.removeBlob(v.Blob)
		}
		return commitResult{}, nil
	}
	return s.addVersion(b, key, &version{DeleteMarker: true, LastModified: s.now()})
}

// saveKey persists a key's versions and installs them; none deletes the key.
func (s *Service) saveKey(b *bucket, k *objectKey) *awsproto.Error {
	if err := s.store.saveKey(b.name, k); err != nil {
		return internalErr(err)
	}
	if len(k.Versions) == 0 {
		delete(b.keys, k.Key)
	} else {
		b.keys[k.Key] = k
	}
	return nil
}

func (s *Service) putObject(w http.ResponseWriter, r *http.Request, bucketName, key string) *awsproto.Error {
	if _, err := s.bucket(bucketName); err != nil {
		return err
	}
	p, aerr := payload(r)
	if aerr != nil {
		return aerr
	}
	v := &version{
		Size: int64(len(p.Data)), ETag: md5ETag(p.Data), LastModified: s.now(), Header: objectHeaders(r),
		ChecksumAlgorithm: p.ChecksumAlgorithm, Checksum: p.Checksum,
	}
	if t := r.Header.Get("X-Amz-Tagging"); t != "" {
		v.Tagging = taggingFromQuery(t)
	}
	blob, err := s.store.putBlob(p.Data)
	if err != nil {
		return internalErr(err)
	}
	v.Blob = blob
	s.mu.Lock()
	res, aerr := s.putVersionChecked(r, bucketName, key, v)
	s.mu.Unlock()
	if aerr != nil {
		s.store.removeBlob(blob)
		return aerr
	}
	res.setHeaders(w)
	w.Header().Set("ETag", v.ETag)
	if v.ChecksumAlgorithm != "" {
		w.Header().Set("X-Amz-Checksum-"+v.ChecksumAlgorithm, v.Checksum)
	}
	if sse := v.Header.Get("X-Amz-Server-Side-Encryption"); sse != "" {
		w.Header().Set("X-Amz-Server-Side-Encryption", sse)
	}
	return nil
}

// putVersionChecked adds v under the write's conditions: If-None-Match: *
// (no current object) and If-Match (the current object's ETag). Called with
// s.mu held.
func (s *Service) putVersionChecked(
	r *http.Request,
	bucketName, key string,
	v *version,
) (commitResult, *awsproto.Error) {
	b, ok := s.buckets[bucketName]
	if !ok {
		return commitResult{}, noSuchBucket(bucketName)
	}
	cur := b.keys[key].current()
	exists := cur != nil && !cur.DeleteMarker
	if inm := r.Header.Get("If-None-Match"); inm != "" {
		if inm == "*" && exists || exists && etagMatches(inm, cur.ETag) {
			return commitResult{}, preconditionFailed()
		}
	}
	if im := r.Header.Get("If-Match"); im != "" {
		if !exists {
			return commitResult{}, noSuchKey()
		}
		if !etagMatches(im, cur.ETag) {
			return commitResult{}, preconditionFailed()
		}
	}
	return s.addVersion(b, key, v)
}

// etagMatches reports whether an If-Match or If-None-Match list names etag.
func etagMatches(list, etag string) bool {
	for e := range strings.SplitSeq(list, ",") {
		e = strings.TrimSpace(e)
		if e == "*" || strings.Trim(strings.TrimPrefix(e, "W/"), `"`) == strings.Trim(etag, `"`) {
			return true
		}
	}
	return false
}

// copySource parses x-amz-copy-source ("bucket/key[?versionId=v]",
// URL-encoded, with or without a leading slash), checks that the caller may
// read it, and returns its data and version.
func (s *Service) copySource(r *http.Request) (string, string, *version, []byte, *awsproto.Error) {
	raw := r.Header.Get("X-Amz-Copy-Source")
	path, query, _ := strings.Cut(raw, "?")
	src, err := url.PathUnescape(path)
	if err != nil {
		return "", "", nil, nil, s3err(http.StatusBadRequest, "InvalidArgument", "Invalid copy source")
	}
	qv, err := url.ParseQuery(query)
	if err != nil {
		return "", "", nil, nil, s3err(http.StatusBadRequest, "InvalidArgument", "Invalid copy source")
	}
	versionID := qv.Get("versionId")
	srcBucket, srcKey, _ := strings.Cut(strings.TrimPrefix(src, "/"), "/")
	if srcBucket == "" || srcKey == "" {
		return "", "", nil, nil, s3err(http.StatusBadRequest, "InvalidArgument", "Invalid copy source")
	}
	if !allowed(r, pick(versionID != "", "s3:GetObjectVersion", "s3:GetObject"), objectARN(srcBucket, srcKey)) {
		return "", "", nil, nil, accessDenied()
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, v, aerr := s.objectVersionLocked(srcBucket, srcKey, versionID)
	if aerr != nil {
		if aerr.Code == "MethodNotAllowed" {
			aerr = s3err(
				http.StatusBadRequest,
				"InvalidRequest",
				"The source of a copy request may not specifically refer to a delete marker by version id.",
			)
		}
		return "", "", nil, nil, aerr
	}
	if im := r.Header.Get("X-Amz-Copy-Source-If-Match"); im != "" && !etagMatches(im, v.ETag) {
		return "", "", nil, nil, preconditionFailed()
	}
	if inm := r.Header.Get("X-Amz-Copy-Source-If-None-Match"); inm != "" && etagMatches(inm, v.ETag) {
		return "", "", nil, nil, preconditionFailed()
	}
	data, err := s.store.blob(v.Blob)
	if err != nil {
		return "", "", nil, nil, internalErr(err)
	}
	return srcBucket, srcKey, v, data, nil
}

func (s *Service) copyObject(w http.ResponseWriter, r *http.Request, bucketName, key string) *awsproto.Error {
	if _, err := s.bucket(bucketName); err != nil {
		return err
	}
	srcBucket, srcKey, so, data, aerr := s.copySource(r)
	if aerr != nil {
		return aerr
	}
	replace := strings.EqualFold(r.Header.Get("X-Amz-Metadata-Directive"), "REPLACE")
	if srcBucket == bucketName && srcKey == key && !replace &&
		r.Header.Get("X-Amz-Storage-Class") == "" && r.Header.Get("X-Amz-Server-Side-Encryption") == "" &&
		!strings.Contains(r.Header.Get("X-Amz-Copy-Source"), "versionId=") {
		return s3err(
			http.StatusBadRequest,
			"InvalidRequest",
			"This copy request is illegal because it is trying to copy an object to itself without changing the object's metadata, storage class, website redirect location or encryption attributes.",
		)
	}
	header := so.Header.Clone()
	if replace {
		header = objectHeaders(r)
	}
	tagging := so.Tagging
	if strings.EqualFold(r.Header.Get("X-Amz-Tagging-Directive"), "REPLACE") {
		tagging = nil
		if t := r.Header.Get("X-Amz-Tagging"); t != "" {
			tagging = taggingFromQuery(t)
		}
	}
	now := s.now()
	v := &version{
		Size: so.Size, ETag: so.ETag, LastModified: now, Header: header, Tagging: tagging,
		ChecksumAlgorithm: so.ChecksumAlgorithm, Checksum: so.Checksum,
	}
	blob, err := s.store.putBlob(data)
	if err != nil {
		return internalErr(err)
	}
	v.Blob = blob
	s.mu.Lock()
	res, aerr := s.putVersionChecked(r, bucketName, key, v)
	s.mu.Unlock()
	if aerr != nil {
		s.store.removeBlob(blob)
		return aerr
	}
	res.setHeaders(w)
	if so.ID != nullVersion {
		w.Header().Set("X-Amz-Copy-Source-Version-Id", so.ID)
	}
	awsproto.WriteXML(w, http.StatusOK, struct {
		XMLName      xml.Name `xml:"CopyObjectResult"`
		XMLNS        string   `xml:"xmlns,attr"`
		LastModified string   `xml:"LastModified"`
		ETag         string   `xml:"ETag"`
	}{XMLNS: xmlns, LastModified: isoTime(now), ETag: v.ETag})
	return nil
}

func (s *Service) getObject(
	w http.ResponseWriter, r *http.Request, bucketName, key string, q url.Values,
) *awsproto.Error {
	v, data, versioned, aerr := s.readVersion(bucketName, key, q.Get("versionId"))
	h := w.Header()
	if aerr != nil {
		if v != nil && v.DeleteMarker {
			h.Set("X-Amz-Delete-Marker", "true")
			h.Set("X-Amz-Version-Id", v.ID)
			h.Set("Last-Modified", v.LastModified.Format(http.TimeFormat))
		}
		return aerr
	}
	if cerr := checkReadConditions(r, v); cerr != nil {
		if cerr.Status == http.StatusNotModified {
			h.Set("ETag", v.ETag)
			h.Set("Last-Modified", v.LastModified.Format(http.TimeFormat))
			w.WriteHeader(http.StatusNotModified)
			return nil
		}
		return cerr
	}
	setObjectHeaders(h, q, v, versioned)
	data, status, aerr := selectBody(h, r, q, v, data)
	if aerr != nil {
		return aerr
	}
	if v.Tagging != nil {
		h.Set("X-Amz-Tagging-Count", fmt.Sprint(bytes.Count(v.Tagging, []byte("<Tag>"))))
	}
	h.Set("Content-Length", fmt.Sprint(len(data)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		send(w, data)
	}
	return nil
}

// readVersion finds the version a read names and its bytes, and whether its
// bucket has ever had versioning. On a delete marker it returns the marker
// with the error.
func (s *Service) readVersion(bucketName, key, versionID string) (*version, []byte, bool, *awsproto.Error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, v, aerr := s.objectVersionLocked(bucketName, key, versionID)
	versioned := b != nil && b.versioning != ""
	if aerr != nil {
		return v, nil, versioned, aerr
	}
	data, err := s.store.blob(v.Blob)
	if err != nil {
		return v, nil, versioned, internalErr(err)
	}
	return v, data, versioned, nil
}

// responseOverrides maps a GetObject's response-* parameters to the headers
// they replace.
var responseOverrides = map[string]string{
	"response-content-type":        "Content-Type",
	"response-content-disposition": "Content-Disposition",
	"response-cache-control":       "Cache-Control",
	"response-content-encoding":    "Content-Encoding",
	"response-content-language":    "Content-Language",
	"response-expires":             "Expires",
}

// setObjectHeaders sets the headers every read of v answers with.
func setObjectHeaders(h http.Header, q url.Values, v *version, versioned bool) {
	for name, vals := range v.Header {
		h[name] = vals
	}
	for param, header := range responseOverrides {
		if val := q.Get(param); val != "" {
			h.Set(header, val)
		}
	}
	h.Set("ETag", v.ETag)
	h.Set("Last-Modified", v.LastModified.Format(http.TimeFormat))
	h.Set("Accept-Ranges", "bytes")
	if versioned {
		h.Set("X-Amz-Version-Id", v.ID)
	}
}

// selectBody cuts the object's bytes to the part or range a read asks for,
// and sets the headers that go with that, checksums included.
func selectBody(h http.Header, r *http.Request, q url.Values, v *version, data []byte) ([]byte, int, *awsproto.Error) {
	checksumMode := strings.EqualFold(r.Header.Get("X-Amz-Checksum-Mode"), "ENABLED")
	if pn := q.Get("partNumber"); pn != "" {
		return selectPart(h, pn, v, data, checksumMode)
	}
	if rng := r.Header.Get("Range"); rng != "" {
		start, end, ok := parseRange(rng, int64(len(data)))
		if !ok {
			h.Set("Content-Range", fmt.Sprintf("bytes */%d", len(data)))
			return nil, 0, s3err(
				http.StatusRequestedRangeNotSatisfiable,
				"InvalidRange",
				"The requested range is not satisfiable",
			)
		}
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		return data[start : end+1], http.StatusPartialContent, nil
	}
	if checksumMode {
		if v.ChecksumAlgorithm != "" {
			h.Set("X-Amz-Checksum-"+v.ChecksumAlgorithm, v.Checksum)
		} else {
			h.Set("X-Amz-Checksum-Crc32", crc32Of(data))
		}
	}
	return data, http.StatusOK, nil
}

// selectPart cuts the object's bytes to one part of a multipart upload (an
// object stored whole is its own part 1).
func selectPart(h http.Header, pn string, v *version, data []byte, checksumMode bool) ([]byte, int, *awsproto.Error) {
	n, err := strconv.Atoi(pn)
	start, end, count, ok := v.partRange(n)
	if err != nil || !ok {
		return nil, 0, s3err(
			http.StatusRequestedRangeNotSatisfiable,
			"InvalidPartNumber",
			"The requested partnumber is not satisfiable",
		)
	}
	h.Set("X-Amz-Mp-Parts-Count", strconv.Itoa(count))
	if len(data) > 0 {
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		data = data[start : end+1]
	}
	status := http.StatusPartialContent
	if len(v.Parts) == 0 {
		status = http.StatusOK
	}
	if checksumMode {
		h.Set("X-Amz-Checksum-Crc32", crc32Of(data))
	}
	return data, status, nil
}

var errNotModified = &awsproto.Error{Status: http.StatusNotModified, Code: "NotModified"}

// checkReadConditions applies If-Match, If-Unmodified-Since, If-None-Match
// and If-Modified-Since in RFC 7232's order, as S3 does.
func checkReadConditions(r *http.Request, v *version) *awsproto.Error {
	modified := v.LastModified.Truncate(time.Second)
	im := r.Header.Get("If-Match")
	if im != "" && !etagMatches(im, v.ETag) {
		return preconditionFailed()
	}
	if im == "" {
		if t, err := http.ParseTime(r.Header.Get("If-Unmodified-Since")); err == nil && modified.After(t) {
			return preconditionFailed()
		}
	}
	inm := r.Header.Get("If-None-Match")
	if inm != "" && etagMatches(inm, v.ETag) {
		return errNotModified
	}
	if inm == "" {
		if t, err := http.ParseTime(r.Header.Get("If-Modified-Since")); err == nil && !modified.After(t) {
			return errNotModified
		}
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
		var n int64
		if _, err := fmt.Sscan(b, &n); err != nil || n <= 0 {
			return 0, 0, false
		}
		start, end = max(size-n, 0), size-1
	default:
		if _, err := fmt.Sscan(a, &start); err != nil {
			return 0, 0, false
		}
		end = size - 1
		if b != "" {
			if _, err := fmt.Sscan(b, &end); err != nil {
				return 0, 0, false
			}
			end = min(end, size-1)
		}
	}
	if start < 0 || start >= size || start > end {
		return 0, 0, false
	}
	return start, end, true
}

func (s *Service) deleteObjects(w http.ResponseWriter, r *http.Request, bucketName string) *awsproto.Error {
	p, aerr := payload(r)
	if aerr != nil {
		return aerr
	}
	var req struct {
		Quiet   bool `xml:"Quiet"`
		Objects []struct {
			Key       string `xml:"Key"`
			VersionID string `xml:"VersionId"`
		} `xml:"Object"`
	}
	if err := xml.Unmarshal(p.Data, &req); err != nil {
		return s3err(http.StatusBadRequest, "MalformedXML", "The XML you provided was not well-formed")
	}
	type deleted struct {
		Key                   string `xml:"Key"`
		VersionID             string `xml:"VersionId,omitempty"`
		DeleteMarker          bool   `xml:"DeleteMarker,omitempty"`
		DeleteMarkerVersionID string `xml:"DeleteMarkerVersionId,omitempty"`
	}
	type failed struct {
		Key       string `xml:"Key"`
		VersionID string `xml:"VersionId,omitempty"`
		Code      string `xml:"Code"`
		Message   string `xml:"Message"`
	}
	out := struct {
		XMLName xml.Name  `xml:"DeleteResult"`
		XMLNS   string    `xml:"xmlns,attr"`
		Deleted []deleted `xml:"Deleted"`
		Errors  []failed  `xml:"Error"`
	}{XMLNS: xmlns}
	s.mu.Lock()
	b, ok := s.buckets[bucketName]
	if !ok {
		s.mu.Unlock()
		return noSuchBucket(bucketName)
	}
	for _, o := range req.Objects {
		action := pick(o.VersionID != "", "s3:DeleteObjectVersion", "s3:DeleteObject")
		if !allowed(r, action, objectARN(bucketName, o.Key)) {
			out.Errors = append(
				out.Errors,
				failed{Key: o.Key, VersionID: o.VersionID, Code: "AccessDenied", Message: "Access Denied"},
			)
			continue
		}
		res, err := s.deleteKey(b, o.Key, o.VersionID)
		if err != nil {
			out.Errors = append(out.Errors, failed{Key: o.Key, VersionID: o.VersionID, Code: err.Code, Message: err.Message})
			continue
		}
		if req.Quiet {
			continue
		}
		d := deleted{Key: o.Key, VersionID: o.VersionID, DeleteMarker: res.deleteMarker}
		if o.VersionID == "" && res.deleteMarker {
			d.DeleteMarkerVersionID = res.versionID
		}
		out.Deleted = append(out.Deleted, d)
	}
	s.mu.Unlock()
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

// setTagging replaces a version's tagging (nil removes it) and persists the key.
func (s *Service) setTagging(bucketName, key, versionID string, tagging []byte) (string, *awsproto.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, v, aerr := s.objectVersionLocked(bucketName, key, versionID)
	if aerr != nil {
		return "", aerr
	}
	k := b.keys[key]
	i, _ := k.find(v.ID)
	nv := *v
	nv.Tagging = tagging
	saved := &objectKey{Key: key, Versions: append([]*version{}, k.Versions...)}
	saved.Versions[i] = &nv
	if err := s.saveKey(b, saved); err != nil {
		return "", err
	}
	if b.versioning != "" {
		return v.ID, nil
	}
	return "", nil
}

func (s *Service) putObjectTagging(
	w http.ResponseWriter,
	r *http.Request,
	bucketName, key, versionID string,
) *awsproto.Error {
	p, aerr := payload(r)
	if aerr != nil {
		return aerr
	}
	var ts tagSet
	if err := xml.Unmarshal(p.Data, &ts); err != nil {
		return s3err(http.StatusBadRequest, "MalformedXML", "The XML you provided was not well-formed")
	}
	ts.XMLNS = xmlns
	doc, err := xml.Marshal(ts)
	if err != nil {
		return internalErr(err)
	}
	vid, aerr := s.setTagging(bucketName, key, versionID, doc)
	if aerr != nil {
		return aerr
	}
	if vid != "" {
		w.Header().Set("X-Amz-Version-Id", vid)
	}
	return nil
}

func (s *Service) deleteObjectTagging(w http.ResponseWriter, bucketName, key, versionID string) *awsproto.Error {
	vid, aerr := s.setTagging(bucketName, key, versionID, nil)
	if aerr != nil {
		return aerr
	}
	if vid != "" {
		w.Header().Set("X-Amz-Version-Id", vid)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Service) getObjectTagging(w http.ResponseWriter, bucketName, key, versionID string) *awsproto.Error {
	b, v, err := s.objectVersion(bucketName, key, versionID)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/xml")
	if b.versioning != "" {
		w.Header().Set("X-Amz-Version-Id", v.ID)
	}
	if v.Tagging == nil {
		send(w, []byte(xml.Header+`<Tagging xmlns="`+xmlns+`"><TagSet></TagSet></Tagging>`))
		return nil
	}
	send(w, v.Tagging)
	return nil
}

// send writes a response body. The status is already sent, so a write that
// fails has no one left to tell.
func send(w http.ResponseWriter, b []byte) {
	_, _ = w.Write(b) //nolint:errcheck // see above
}

func isoTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func parseISOTime(s string) time.Time {
	t, err := time.Parse("2006-01-02T15:04:05.000Z", s)
	if err != nil {
		return time.Time{}
	}
	return t
}

func md5ETag(data []byte) string {
	sum := md5.Sum(data) //nolint:gosec // S3's ETag is an MD5 by definition
	return `"` + hex.EncodeToString(sum[:]) + `"`
}
