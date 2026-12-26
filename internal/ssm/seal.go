// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package ssm

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
)

// newSeal makes the AES-GCM key a Service seals SecureString values with.
// It is random per instance: the ciphertext is opaque, as AWS's is to a
// caller without the KMS key.
func newSeal() cipher.AEAD {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic(err) // crypto/rand.Read does not fail on supported platforms
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err) // a 32-byte key is always valid
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return aead
}

// sealed is value as base64 ciphertext.
func (s *Service) sealed(value string) string {
	nonce := make([]byte, s.seal.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(s.seal.Seal(nonce, nonce, []byte(value), nil))
}

// shown is the value a read returns: a SecureString's plaintext only when
// the caller asked for it, as on AWS, where code that forgets to ask gets
// ciphertext.
func (v *paramVersion) shown(plain bool) string {
	if v.Type == typeSecureString && !plain {
		return v.Sealed
	}
	return v.Value
}
