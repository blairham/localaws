// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package s3

import "errors"

// ErrAuthUnavailable is NewAuthenticator's answer until SigV4 verification
// is wired to localiam's verify and policy packages.
var ErrAuthUnavailable = errors.New("-auth sigv4: not available in this build yet")

// NewAuthenticator is the Authenticator for an -auth-config: SigV4
// signatures (header and presigned, static keys and session tokens) checked
// by localiam's verify package, and policies evaluated by its policy package.
func NewAuthenticator(c *AuthConfig) (Authenticator, error) {
	_ = c
	return nil, ErrAuthUnavailable
}
