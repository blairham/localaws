// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"bufio"
	"bytes"
	"crypto/md5"  //nolint:gosec // Content-MD5 is an MD5 by definition
	"crypto/sha1" //nolint:gosec // S3's SHA1 checksum algorithm, not a security use
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"
	"hash/crc32"
	"hash/crc64"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

// Payload is a request body as S3 received it: the bytes, undone from
// aws-chunked if it came that way, and its declared checksums.
type Payload struct {
	Trailers          http.Header
	ChecksumAlgorithm string
	Checksum          string
	Data              []byte
}

// checksumAlgorithms are S3's, by the x-amz-checksum-<name> header suffix.
var checksumAlgorithms = []string{"crc32", "crc32c", "crc64nvme", "sha1", "sha256"}

var crc64NVMETable = crc64.MakeTable(0x9a6c9329ac4bc9b5)

func checksumHash(alg string) hash.Hash {
	switch strings.ToLower(alg) {
	case "crc32":
		return crc32.NewIEEE()
	case "crc32c":
		return crc32.New(crc32.MakeTable(crc32.Castagnoli))
	case "crc64nvme":
		return crc64.New(crc64NVMETable)
	case "sha1":
		return sha1.New() //nolint:gosec // see the import
	case "sha256":
		return sha256.New()
	}
	return nil
}

// checksumOf is data's checksum under alg, base64 as S3 writes it.
func checksumOf(alg string, data []byte) string {
	h := checksumHash(alg)
	if h == nil {
		return ""
	}
	h.Write(data)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// crc32Of is data's CRC32, the checksum answered for an object stored
// without one.
func crc32Of(data []byte) string {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], crc32.ChecksumIEEE(data))
	return base64.StdEncoding.EncodeToString(b[:])
}

// readPayload reads and checks a request body: the aws-chunked framing, the
// hash x-amz-content-sha256 declares, Content-MD5, and any x-amz-checksum-*
// header or trailer. A body an Authenticator verifies (a VerifiedBody) comes
// already undone from its framing and checked, chunk signatures included;
// any other body is checked here for what needs no key.
func readPayload(r *http.Request) (*Payload, *awsproto.Error) {
	p := &Payload{}
	if r.Body == nil {
		return p, nil
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, bodyErr(err)
	}
	p.Data = raw
	if vb, ok := r.Body.(VerifiedBody); ok {
		p.Trailers = vb.Trailer()
	} else if aerr := p.unframe(r); aerr != nil {
		return nil, aerr
	}
	if want := r.Header.Get("Content-Md5"); want != "" {
		sum := md5.Sum(p.Data) //nolint:gosec // Content-MD5 is an MD5 by definition
		if base64.StdEncoding.EncodeToString(sum[:]) != want {
			return nil, s3err(http.StatusBadRequest, "BadDigest",
				"The Content-MD5 you specified did not match what we received.")
		}
	}
	if aerr := p.checkChecksums(r); aerr != nil {
		return nil, aerr
	}
	return p, nil
}

// unframe decodes an aws-chunked body, or checks a plain body against its
// x-amz-content-sha256 when that is a hash (not UNSIGNED-PAYLOAD).
func (p *Payload) unframe(r *http.Request) *awsproto.Error {
	if !awsproto.IsAWSChunked(r) {
		sha := r.Header.Get("X-Amz-Content-Sha256")
		if len(sha) != 64 {
			return nil
		}
		sum := sha256.Sum256(p.Data)
		if !strings.EqualFold(hex.EncodeToString(sum[:]), sha) {
			return s3err(http.StatusBadRequest, "XAmzContentSHA256Mismatch",
				"The provided 'x-amz-content-sha256' header does not match what was computed.")
		}
		return nil
	}
	if aerr := p.decodeChunked(); aerr != nil {
		return aerr
	}
	if dl := r.Header.Get("X-Amz-Decoded-Content-Length"); dl != "" {
		if n, err := strconv.Atoi(dl); err != nil || n != len(p.Data) {
			return s3err(http.StatusBadRequest, "IncompleteBody",
				"The request body is shorter than x-amz-decoded-content-length.")
		}
	}
	return nil
}

// checkChecksums checks every x-amz-checksum-* header or trailer against
// the body, and records the first as the object's checksum. A header is the
// body's checksum on every request with a body (as localiam checks it),
// except on CompleteMultipartUpload, where it is the whole object's, and a
// copy, which has no body.
func (p *Payload) checkChecksums(r *http.Request) *awsproto.Error {
	complete := r.Method == http.MethodPost && r.URL.Query().Has("uploadId")
	headers := r.Method != http.MethodGet && r.Method != http.MethodHead && !complete &&
		r.Header.Get("X-Amz-Copy-Source") == ""
	for _, alg := range checksumAlgorithms {
		name := "x-amz-checksum-" + alg
		var v string
		if headers {
			v = r.Header.Get(name)
		}
		if v == "" && p.Trailers != nil {
			v = p.Trailers.Get(name)
		}
		if v == "" {
			continue
		}
		if got := checksumOf(alg, p.Data); got != v {
			return s3err(http.StatusBadRequest, "BadDigest",
				fmt.Sprintf("The %s you specified did not match the calculated checksum.", strings.ToUpper(alg)))
		}
		if p.ChecksumAlgorithm == "" {
			p.ChecksumAlgorithm, p.Checksum = strings.ToUpper(alg), v
		}
	}
	return nil
}

// badChunked is the error for a body that is not valid aws-chunked framing.
func badChunked(format string, args ...any) *awsproto.Error {
	return s3err(http.StatusBadRequest, "IncompleteBody", "aws-chunked: "+fmt.Sprintf(format, args...))
}

// decodeChunked undoes aws-chunked framing: "<hex size>[;chunk-signature=<sig>]\r\n<data>\r\n"
// chunks, a zero-size one, then trailing headers and a blank line. With
// auth off nothing checks the signatures; with it, the Authenticator's
// VerifiedBody has done this already.
func (p *Payload) decodeChunked() *awsproto.Error {
	br := bufio.NewReader(bytes.NewReader(p.Data))
	data, aerr := readChunks(br)
	if aerr != nil {
		return aerr
	}
	if aerr := p.readTrailers(br); aerr != nil {
		return aerr
	}
	p.Data = data
	return nil
}

// readChunks reads the chunks up to and including the zero-size one, and
// returns the data they carry.
func readChunks(br *bufio.Reader) ([]byte, *awsproto.Error) {
	bad := badChunked
	var out bytes.Buffer
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, bad("reading a chunk header: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		sizeText, _, _ := strings.Cut(line, ";")
		size, err := strconv.ParseInt(strings.TrimSpace(sizeText), 16, 64)
		if err != nil || size < 0 {
			return nil, bad("bad chunk size %q", sizeText)
		}
		// Copied, never allocated by the size the client declares: a chunk
		// can only be as long as the body that is already read.
		if n, err := io.CopyN(&out, br, size); err != nil || n != size {
			return nil, bad("short chunk: %d of %d bytes", n, size)
		}
		if size == 0 {
			return out.Bytes(), nil
		}
		if crlf, err := br.ReadString('\n'); err != nil || strings.TrimRight(crlf, "\r\n") != "" {
			return nil, bad("missing chunk terminator")
		}
	}
}

// readTrailers reads what follows the zero chunk's header line: either a
// bare CRLF (no trailers) or trailer lines and then a blank line. A body
// that ends without the blank line is accepted, as S3 accepts it.
func (p *Payload) readTrailers(br *bufio.Reader) *awsproto.Error {
	for done := false; !done; {
		line, err := br.ReadString('\n')
		done = err != nil // io.EOF: the last line, read without its CRLF
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			return nil
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return badChunked("bad trailer %q", line)
		}
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "x-amz-trailer-signature" {
			continue // no key to check it with; see decodeChunked
		}
		if p.Trailers == nil {
			p.Trailers = http.Header{}
		}
		p.Trailers.Set(name, strings.TrimSpace(value))
	}
	return nil
}
