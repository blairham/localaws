// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kms

import (
	"bytes"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1" //nolint:gosec // RSAES_OAEP_SHA_1 is one of KMS's encryption algorithms
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/json"
	"hash"
	"net/http"
	"slices"
	"strings"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

const (
	// blobMagic starts every symmetric ciphertext localaws makes: the
	// format is magic, key ID length, key ID, material index, nonce, sealed
	// data, so Decrypt finds the key without a KeyId, as KMS does.
	blobMagic   = "lkms"
	maxMessage  = 4096
	nonceSize   = 12
	maxRandom   = 1024
	hmacKeySize = 64
)

// usageFor is the usage a key of spec gets, checking the one asked for.
func usageFor(spec, asked string) (string, error) {
	var allowed []string
	switch {
	case spec == specSymmetric:
		allowed = []string{usageEncrypt}
	case strings.HasPrefix(spec, "RSA_"):
		if rsaBits(spec) == 0 {
			return "", unsupportedSpec(spec)
		}
		allowed = []string{usageEncrypt, usageSign}
	case strings.HasPrefix(spec, "ECC_NIST_"):
		if curve(spec) == nil {
			return "", unsupportedSpec(spec)
		}
		allowed = []string{usageSign}
	case strings.HasPrefix(spec, "HMAC_"):
		if macHash(macAlgorithm(spec)) == nil {
			return "", unsupportedSpec(spec)
		}
		allowed = []string{usageMAC}
	default:
		return "", unsupportedSpec(spec)
	}
	if asked == "" {
		return allowed[0], nil
	}
	for _, u := range allowed {
		if u == asked {
			return u, nil
		}
	}
	return "", validation("KeyUsage %s is not valid for KeySpec %s", asked, spec)
}

func unsupportedSpec(spec string) error {
	return unsupported("localaws does not make %s keys", spec)
}

func rsaBits(spec string) int {
	switch spec {
	case "RSA_2048":
		return 2048
	case "RSA_3072":
		return 3072
	case "RSA_4096":
		return 4096
	}
	return 0
}

func curve(spec string) elliptic.Curve {
	switch spec {
	case "ECC_NIST_P256":
		return elliptic.P256()
	case "ECC_NIST_P384":
		return elliptic.P384()
	case "ECC_NIST_P521":
		return elliptic.P521()
	}
	return nil
}

// newMaterial makes key material for k: another version for symmetric
// keys (rotation keeps the old ones), the one key pair for asymmetric keys.
func newMaterial(k *key) error {
	switch {
	case k.spec == specSymmetric:
		m := make([]byte, 32)
		if _, err := rand.Read(m); err != nil {
			return err
		}
		k.material = append(k.material, m)
	case strings.HasPrefix(k.spec, "HMAC_"):
		m := make([]byte, hmacKeySize)
		if _, err := rand.Read(m); err != nil {
			return err
		}
		k.material = append(k.material, m)
	case strings.HasPrefix(k.spec, "RSA_"):
		bits := rsaBits(k.spec)
		if bits < 2048 {
			return unsupportedSpec(k.spec)
		}
		priv, err := rsa.GenerateKey(rand.Reader, bits)
		if err != nil {
			return err
		}
		k.signer = priv
	default:
		priv, err := ecdsa.GenerateKey(curve(k.spec), rand.Reader)
		if err != nil {
			return err
		}
		k.signer = priv
	}
	return nil
}

func encryptionAlgorithms(spec string) []string {
	if spec == specSymmetric {
		return []string{specSymmetric}
	}
	return []string{"RSAES_OAEP_SHA_1", "RSAES_OAEP_SHA_256"}
}

func signingAlgorithms(spec string) []string {
	switch spec {
	case "ECC_NIST_P256":
		return []string{"ECDSA_SHA_256"}
	case "ECC_NIST_P384":
		return []string{"ECDSA_SHA_384"}
	case "ECC_NIST_P521":
		return []string{"ECDSA_SHA_512"}
	}
	return []string{
		"RSASSA_PSS_SHA_256", "RSASSA_PSS_SHA_384", "RSASSA_PSS_SHA_512",
		"RSASSA_PKCS1_V1_5_SHA_256", "RSASSA_PKCS1_V1_5_SHA_384", "RSASSA_PKCS1_V1_5_SHA_512",
	}
}

// macAlgorithm is the MAC algorithm of an HMAC key spec: HMAC_256 is
// HMAC_SHA_256.
func macAlgorithm(spec string) string { return "HMAC_SHA_" + strings.TrimPrefix(spec, "HMAC_") }

func macHash(alg string) func() hash.Hash {
	switch alg {
	case "HMAC_SHA_224":
		return sha256.New224
	case "HMAC_SHA_256":
		return sha256.New
	case "HMAC_SHA_384":
		return sha512.New384
	case "HMAC_SHA_512":
		return sha512.New
	}
	return nil
}

// digestOf is the hash a signing algorithm names by its suffix.
func digestOf(alg string) crypto.Hash {
	switch {
	case strings.HasSuffix(alg, "_SHA_256"):
		return crypto.SHA256
	case strings.HasSuffix(alg, "_SHA_384"):
		return crypto.SHA384
	case strings.HasSuffix(alg, "_SHA_512"):
		return crypto.SHA512
	}
	return 0
}

func oaepHash(alg string) hash.Hash {
	switch alg {
	case "RSAES_OAEP_SHA_1":
		return sha1.New() //nolint:gosec // a KMS encryption algorithm, not a choice made here
	case "RSAES_OAEP_SHA_256":
		return sha256.New()
	}
	return nil
}

func invalidCiphertext() error {
	return awsproto.Errorf(http.StatusBadRequest, "InvalidCiphertextException", "")
}

func (s *Service) cryptoOps(ops map[string]awsproto.JSONOp) {
	ops["Encrypt"] = s.encryptOp
	ops["Decrypt"] = s.decryptOp
	ops["ReEncrypt"] = s.reEncrypt
	ops["GenerateDataKey"] = s.generateDataKey(true)
	ops["GenerateDataKeyWithoutPlaintext"] = s.generateDataKey(false)
	ops["GenerateRandom"] = s.generateRandom
	ops["Sign"] = s.sign
	ops["Verify"] = s.verify
	ops["GetPublicKey"] = s.getPublicKey
	ops["GenerateMac"] = s.generateMac
	ops["VerifyMac"] = s.verifyMac
}

// aad is an encryption context as additional authenticated data: its JSON,
// which encoding/json writes with sorted keys, so equal contexts are equal
// bytes.
func aad(ctx map[string]string) []byte {
	if len(ctx) == 0 {
		return nil
	}
	b, err := json.Marshal(ctx)
	if err != nil {
		return nil
	}
	return b
}

// encrypt encrypts plaintext under k with alg, returning the ciphertext and
// the algorithm used.
func encrypt(k *key, plaintext []byte, ctx map[string]string, alg string) ([]byte, string, error) {
	if err := usable(k); err != nil {
		return nil, "", err
	}
	if err := wantUsage(k, usageEncrypt); err != nil {
		return nil, "", err
	}
	if k.spec == specSymmetric {
		if alg != "" && alg != specSymmetric {
			return nil, "", validation("EncryptionAlgorithm %s is not valid for a symmetric key", alg)
		}
		blob, err := sealSymmetric(k, plaintext, ctx)
		return blob, specSymmetric, err
	}
	h := oaepHash(alg)
	if h == nil {
		return nil, "", validation("EncryptionAlgorithm %q is not valid for %s; use RSAES_OAEP_SHA_1 or "+
			"RSAES_OAEP_SHA_256", alg, k.spec)
	}
	pub, ok := k.signer.Public().(*rsa.PublicKey)
	if !ok {
		return nil, "", wantUsage(k, usageSign)
	}
	blob, err := rsa.EncryptOAEP(h, rand.Reader, pub, plaintext, nil)
	if err != nil {
		return nil, "", validation("Plaintext is too long for %s with %s", k.spec, alg)
	}
	return blob, alg, nil
}

func sealSymmetric(k *key, plaintext []byte, ctx map[string]string) ([]byte, error) {
	idx := len(k.material) - 1
	gcm, err := gcmFor(k.material[idx])
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, nonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.WriteString(blobMagic)
	b.WriteByte(byte(len(k.id)))
	b.WriteString(k.id)
	b.WriteByte(byte(idx))
	b.Write(nonce)
	return gcm.Seal(b.Bytes(), nonce, plaintext, aad(ctx)), nil
}

func gcmFor(material []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(material)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// blobKeyID is the key ID a symmetric ciphertext names, or "" when blob is
// not one localaws made.
func blobKeyID(blob []byte) string {
	if len(blob) < len(blobMagic)+1 || string(blob[:len(blobMagic)]) != blobMagic {
		return ""
	}
	n := int(blob[len(blobMagic)])
	start := len(blobMagic) + 1
	if len(blob) < start+n+1+nonceSize {
		return ""
	}
	return string(blob[start : start+n])
}

func openSymmetric(k *key, blob []byte, ctx map[string]string) ([]byte, error) {
	start := len(blobMagic) + 1 + len(k.id)
	idx := int(blob[start])
	if idx >= len(k.material) {
		return nil, invalidCiphertext()
	}
	gcm, err := gcmFor(k.material[idx])
	if err != nil {
		return nil, err
	}
	nonce := blob[start+1 : start+1+nonceSize]
	plain, err := gcm.Open(nil, nonce, blob[start+1+nonceSize:], aad(ctx))
	if err != nil {
		return nil, invalidCiphertext()
	}
	return plain, nil
}

// decryptSymmetric decrypts a ciphertext localaws made under the key id it
// names; keyID, when given, must name that same key.
func (s *Service) decryptSymmetric(
	r *http.Request, blob []byte, id, keyID string, ctx map[string]string,
) ([]byte, *key, string, error) {
	k, ok := s.keys[awsproto.Region(r)+"/"+id]
	if !ok {
		return nil, nil, "", invalidCiphertext()
	}
	if keyID != "" {
		named, err := s.resolve(r, keyID)
		if err != nil {
			return nil, nil, "", err
		}
		if named != k {
			return nil, nil, "", awsproto.Errorf(http.StatusBadRequest, "IncorrectKeyException",
				"The key ID in the request does not identify a CMK that can perform this operation.")
		}
	}
	if err := usable(k); err != nil {
		return nil, nil, "", err
	}
	plain, err := openSymmetric(k, blob, ctx)
	return plain, k, specSymmetric, err
}

// decrypt finds the key of blob (keyID, when given, must name it) and
// decrypts it.
func (s *Service) decrypt(
	r *http.Request, blob []byte, keyID string, ctx map[string]string, alg string,
) ([]byte, *key, string, error) {
	if len(blob) == 0 {
		return nil, nil, "", validation("CiphertextBlob must not be empty")
	}
	if id := blobKeyID(blob); id != "" {
		return s.decryptSymmetric(r, blob, id, keyID, ctx)
	}
	// Not a symmetric ciphertext: an RSA one, which needs its key named.
	if keyID == "" {
		return nil, nil, "", invalidCiphertext()
	}
	k, err := s.resolve(r, keyID)
	if err != nil {
		return nil, nil, "", err
	}
	err = usable(k)
	if err == nil {
		err = wantUsage(k, usageEncrypt)
	}
	if err != nil {
		return nil, nil, "", err
	}
	priv, ok := k.signer.(*rsa.PrivateKey)
	h := oaepHash(alg)
	if !ok || h == nil {
		return nil, nil, "", invalidCiphertext()
	}
	plain, err := rsa.DecryptOAEP(h, nil, priv, blob, nil)
	if err != nil {
		return nil, nil, "", invalidCiphertext()
	}
	return plain, k, alg, nil
}

func checkLen(name string, b []byte) error {
	if len(b) == 0 || len(b) > maxMessage {
		return validation("%s must be between 1 and %d bytes, not %d", name, maxMessage, len(b))
	}
	return nil
}

func (s *Service) encryptOp(r *http.Request, body []byte) (any, error) {
	var in struct {
		EncryptionContext   map[string]string
		KeyID               string `json:"KeyId"`
		EncryptionAlgorithm string
		Plaintext           []byte
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if err := checkLen("Plaintext", in.Plaintext); err != nil {
		return nil, err
	}
	k, err := s.resolve(r, in.KeyID)
	if err != nil {
		return nil, err
	}
	blob, alg, err := encrypt(k, in.Plaintext, in.EncryptionContext, in.EncryptionAlgorithm)
	if err != nil {
		return nil, err
	}
	return map[string]any{fieldCiphertextBlob: blob, fieldKeyID: k.arn, "EncryptionAlgorithm": alg}, nil
}

func (s *Service) decryptOp(r *http.Request, body []byte) (any, error) {
	var in struct {
		EncryptionContext   map[string]string
		KeyID               string `json:"KeyId"`
		EncryptionAlgorithm string
		CiphertextBlob      []byte
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	plain, k, alg, err := s.decrypt(r, in.CiphertextBlob, in.KeyID, in.EncryptionContext, in.EncryptionAlgorithm)
	if err != nil {
		return nil, err
	}
	return map[string]any{"Plaintext": plain, fieldKeyID: k.arn, "EncryptionAlgorithm": alg}, nil
}

func (s *Service) reEncrypt(r *http.Request, body []byte) (any, error) {
	var in struct {
		SourceEncryptionContext        map[string]string
		DestinationEncryptionContext   map[string]string
		SourceKeyID                    string `json:"SourceKeyId"`
		SourceEncryptionAlgorithm      string
		DestinationKeyID               string `json:"DestinationKeyId"`
		DestinationEncryptionAlgorithm string
		CiphertextBlob                 []byte
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	plain, src, srcAlg, err := s.decrypt(r, in.CiphertextBlob, in.SourceKeyID, in.SourceEncryptionContext,
		in.SourceEncryptionAlgorithm)
	if err != nil {
		return nil, err
	}
	dst, err := s.resolve(r, in.DestinationKeyID)
	if err != nil {
		return nil, err
	}
	blob, dstAlg, err := encrypt(dst, plain, in.DestinationEncryptionContext, in.DestinationEncryptionAlgorithm)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		fieldCiphertextBlob: blob, "SourceKeyId": src.arn, fieldKeyID: dst.arn,
		"SourceEncryptionAlgorithm": srcAlg, "DestinationEncryptionAlgorithm": dstAlg,
	}, nil
}

func (s *Service) generateDataKey(withPlaintext bool) awsproto.JSONOp {
	return func(r *http.Request, body []byte) (any, error) {
		var in struct {
			EncryptionContext map[string]string
			KeyID             string `json:"KeyId"`
			KeySpec           string
			NumberOfBytes     int
		}
		if err := awsproto.Decode(body, &in); err != nil {
			return nil, err
		}
		n := in.NumberOfBytes
		switch {
		case in.KeySpec != "" && n != 0:
			return nil, validation("Specify KeySpec or NumberOfBytes, not both")
		case in.KeySpec == "AES_256":
			n = 32
		case in.KeySpec == "AES_128":
			n = 16
		case in.KeySpec != "":
			return nil, validation("KeySpec must be AES_256 or AES_128, not %s", in.KeySpec)
		case n == 0:
			return nil, validation("Specify KeySpec or NumberOfBytes")
		}
		if n < 1 || n > maxRandom {
			return nil, validation("NumberOfBytes must be between 1 and %d, not %d", maxRandom, n)
		}
		k, err := s.resolve(r, in.KeyID)
		if err != nil {
			return nil, err
		}
		if k.spec != specSymmetric {
			return nil, awsproto.Errorf(http.StatusBadRequest, "InvalidKeyUsageException",
				"%s is not a symmetric encryption key, so it cannot generate data keys.", k.arn)
		}
		dataKey := make([]byte, n)
		if _, err = rand.Read(dataKey); err != nil {
			return nil, err
		}
		blob, _, err := encrypt(k, dataKey, in.EncryptionContext, "")
		if err != nil {
			return nil, err
		}
		out := map[string]any{fieldCiphertextBlob: blob, fieldKeyID: k.arn}
		if withPlaintext {
			out["Plaintext"] = dataKey
		}
		return out, nil
	}
}

func (s *Service) generateRandom(_ *http.Request, body []byte) (any, error) {
	var in struct{ NumberOfBytes int }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if in.NumberOfBytes < 1 || in.NumberOfBytes > maxRandom {
		return nil, validation("NumberOfBytes must be between 1 and %d, not %d", maxRandom, in.NumberOfBytes)
	}
	b := make([]byte, in.NumberOfBytes)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return map[string]any{"Plaintext": b}, nil
}

// ---- signing ----

type signInput struct {
	KeyID            string `json:"KeyId"`
	Message          []byte
	MessageType      string
	SigningAlgorithm string
	Signature        []byte
}

// signingKey checks a Sign or Verify request and returns its key and the
// digest to sign.
func (s *Service) signingKey(r *http.Request, in *signInput) (*key, []byte, crypto.Hash, error) {
	if err := checkLen("Message", in.Message); err != nil {
		return nil, nil, 0, err
	}
	k, err := s.resolve(r, in.KeyID)
	if err != nil {
		return nil, nil, 0, err
	}
	if err := usable(k); err != nil {
		return nil, nil, 0, err
	}
	if err := wantUsage(k, usageSign); err != nil {
		return nil, nil, 0, err
	}
	supported := signingAlgorithms(k.spec)
	if !slices.Contains(supported, in.SigningAlgorithm) {
		return nil, nil, 0, awsproto.Errorf(http.StatusBadRequest, "InvalidKeyUsageException",
			"SigningAlgorithm %q is not valid for %s; use one of %s", in.SigningAlgorithm, k.spec,
			strings.Join(supported, ", "))
	}
	h := digestOf(in.SigningAlgorithm)
	switch in.MessageType {
	case "", "RAW":
		d := h.New()
		d.Write(in.Message)
		return k, d.Sum(nil), h, nil
	case "DIGEST":
		if len(in.Message) != h.Size() {
			return nil, nil, 0, validation("Digest is %d bytes; %s needs %d", len(in.Message),
				in.SigningAlgorithm, h.Size())
		}
		return k, in.Message, h, nil
	}
	return nil, nil, 0, validation("MessageType must be RAW or DIGEST, not %s", in.MessageType)
}

func (s *Service) sign(r *http.Request, body []byte) (any, error) {
	var in signInput
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	k, digest, h, err := s.signingKey(r, &in)
	if err != nil {
		return nil, err
	}
	var sig []byte
	switch priv := k.signer.(type) {
	case *rsa.PrivateKey:
		if strings.HasPrefix(in.SigningAlgorithm, "RSASSA_PSS_") {
			sig, err = rsa.SignPSS(rand.Reader, priv, h, digest, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
		} else {
			sig, err = rsa.SignPKCS1v15(rand.Reader, priv, h, digest)
		}
	case *ecdsa.PrivateKey:
		sig, err = ecdsa.SignASN1(rand.Reader, priv, digest)
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{fieldKeyID: k.arn, "Signature": sig, "SigningAlgorithm": in.SigningAlgorithm}, nil
}

func (s *Service) verify(r *http.Request, body []byte) (any, error) {
	var in signInput
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	k, digest, h, err := s.signingKey(r, &in)
	if err != nil {
		return nil, err
	}
	valid := false
	switch pub := k.signer.Public().(type) {
	case *rsa.PublicKey:
		if strings.HasPrefix(in.SigningAlgorithm, "RSASSA_PSS_") {
			valid = rsa.VerifyPSS(pub, h, digest, in.Signature,
				&rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash}) == nil
		} else {
			valid = rsa.VerifyPKCS1v15(pub, h, digest, in.Signature) == nil
		}
	case *ecdsa.PublicKey:
		valid = ecdsa.VerifyASN1(pub, digest, in.Signature)
	}
	if !valid {
		return nil, awsproto.Errorf(http.StatusBadRequest, "KMSInvalidSignatureException", "")
	}
	return map[string]any{fieldKeyID: k.arn, "SignatureValid": true, "SigningAlgorithm": in.SigningAlgorithm}, nil
}

func (s *Service) getPublicKey(r *http.Request, body []byte) (any, error) {
	k, err := s.keyFrom(r, body)
	if err != nil {
		return nil, err
	}
	if k.signer == nil {
		return nil, unsupported("%s is not an asymmetric key, so it has no public key.", k.arn)
	}
	err = usable(k)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKIXPublicKey(k.signer.Public())
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		fieldKeyID: k.arn, "PublicKey": der, "KeySpec": k.spec, "CustomerMasterKeySpec": k.spec, "KeyUsage": k.usage,
	}
	if k.usage == usageEncrypt {
		out["EncryptionAlgorithms"] = encryptionAlgorithms(k.spec)
	} else {
		out["SigningAlgorithms"] = signingAlgorithms(k.spec)
	}
	return out, nil
}

// ---- MACs ----

type macInput struct {
	KeyID        string `json:"KeyId"`
	Message      []byte
	MacAlgorithm string
	Mac          []byte
}

func (s *Service) mac(r *http.Request, in *macInput) (*key, []byte, error) {
	if err := checkLen("Message", in.Message); err != nil {
		return nil, nil, err
	}
	k, err := s.resolve(r, in.KeyID)
	if err != nil {
		return nil, nil, err
	}
	if err := usable(k); err != nil {
		return nil, nil, err
	}
	if err := wantUsage(k, usageMAC); err != nil {
		return nil, nil, err
	}
	if in.MacAlgorithm != macAlgorithm(k.spec) {
		return nil, nil, awsproto.Errorf(http.StatusBadRequest, "InvalidKeyUsageException",
			"MacAlgorithm %q is not valid for %s; use %s", in.MacAlgorithm, k.spec, macAlgorithm(k.spec))
	}
	m := hmac.New(macHash(in.MacAlgorithm), k.material[0])
	m.Write(in.Message)
	return k, m.Sum(nil), nil
}

func (s *Service) generateMac(r *http.Request, body []byte) (any, error) {
	var in macInput
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	k, sum, err := s.mac(r, &in)
	if err != nil {
		return nil, err
	}
	return map[string]any{fieldKeyID: k.arn, "Mac": sum, "MacAlgorithm": in.MacAlgorithm}, nil
}

func (s *Service) verifyMac(r *http.Request, body []byte) (any, error) {
	var in macInput
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	k, sum, err := s.mac(r, &in)
	if err != nil {
		return nil, err
	}
	if !hmac.Equal(sum, in.Mac) {
		return nil, awsproto.Errorf(http.StatusBadRequest, "KMSInvalidMacException", "")
	}
	return map[string]any{fieldKeyID: k.arn, "MacValid": true, "MacAlgorithm": in.MacAlgorithm}, nil
}
