// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package gateway_test

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
)

func newKey(t *testing.T, c *kms.Client, in *kms.CreateKeyInput) *kmstypes.KeyMetadata {
	t.Helper()
	return must(c.CreateKey(ctx, in))(t).KeyMetadata
}

func TestKMSSymmetric(t *testing.T) {
	cfg, _ := setup(t)
	c := kms.NewFromConfig(cfg)

	k := newKey(t, c, &kms.CreateKeyInput{
		Description: aws.String("app data"),
		Tags:        []kmstypes.Tag{{TagKey: aws.String("env"), TagValue: aws.String("dev")}},
	})
	if k.KeySpec != kmstypes.KeySpecSymmetricDefault || k.KeyUsage != kmstypes.KeyUsageTypeEncryptDecrypt ||
		k.KeyState != kmstypes.KeyStateEnabled || !k.Enabled || k.KeyManager != kmstypes.KeyManagerTypeCustomer ||
		*k.Arn != "arn:aws:kms:us-east-1:000000000000:key/"+*k.KeyId {
		t.Fatalf("created key = %+v", k)
	}
	must(c.CreateAlias(ctx, &kms.CreateAliasInput{AliasName: aws.String("alias/app"), TargetKeyId: k.KeyId}))(t)
	for _, ref := range []string{*k.KeyId, *k.Arn, "alias/app", "arn:aws:kms:us-east-1:000000000000:alias/app"} {
		got := must(c.DescribeKey(ctx, &kms.DescribeKeyInput{KeyId: aws.String(ref)}))(t).KeyMetadata
		if *got.KeyId != *k.KeyId {
			t.Fatalf("DescribeKey(%s) = %s", ref, *got.KeyId)
		}
	}

	// Encrypt and decrypt: the ciphertext names its key, so Decrypt needs no
	// KeyId, and the encryption context must match exactly.
	ec := map[string]string{"tenant": "a", "purpose": "test"}
	enc := must(
		c.Encrypt(ctx, &kms.EncryptInput{KeyId: aws.String("alias/app"), Plaintext: []byte("secret"), EncryptionContext: ec}),
	)(
		t,
	)
	if *enc.KeyId != *k.Arn || bytes.Contains(enc.CiphertextBlob, []byte("secret")) {
		t.Fatalf("encrypt = %+v", enc)
	}
	dec := must(c.Decrypt(ctx, &kms.DecryptInput{CiphertextBlob: enc.CiphertextBlob, EncryptionContext: ec}))(t)
	if string(dec.Plaintext) != "secret" || *dec.KeyId != *k.Arn {
		t.Fatalf("decrypt = %q %s", dec.Plaintext, *dec.KeyId)
	}
	_, err := c.Decrypt(
		ctx,
		&kms.DecryptInput{CiphertextBlob: enc.CiphertextBlob, EncryptionContext: map[string]string{"tenant": "b"}},
	)
	wantCode(t, err, "InvalidCiphertextException")
	tampered := bytes.Clone(enc.CiphertextBlob)
	tampered[len(tampered)-1] ^= 1
	_, err = c.Decrypt(ctx, &kms.DecryptInput{CiphertextBlob: tampered, EncryptionContext: ec})
	wantCode(t, err, "InvalidCiphertextException")

	other := newKey(t, c, &kms.CreateKeyInput{})
	_, err = c.Decrypt(
		ctx,
		&kms.DecryptInput{CiphertextBlob: enc.CiphertextBlob, EncryptionContext: ec, KeyId: other.KeyId},
	)
	wantCode(t, err, "IncorrectKeyException")

	// ReEncrypt moves a ciphertext to another key without exposing it.
	re := must(c.ReEncrypt(ctx, &kms.ReEncryptInput{
		CiphertextBlob: enc.CiphertextBlob, SourceEncryptionContext: ec, DestinationKeyId: other.KeyId,
	}))(t)
	if *re.SourceKeyId != *k.Arn || *re.KeyId != *other.Arn {
		t.Fatalf("re-encrypt = %+v", re)
	}
	if got := must(
		c.Decrypt(ctx, &kms.DecryptInput{CiphertextBlob: re.CiphertextBlob}),
	)(
		t,
	).Plaintext; string(
		got,
	) != "secret" {
		t.Fatalf("re-encrypted plaintext = %q", got)
	}

	// Data keys: the plaintext and the ciphertext are the same key.
	dk := must(c.GenerateDataKey(ctx, &kms.GenerateDataKeyInput{KeyId: k.KeyId, KeySpec: kmstypes.DataKeySpecAes256}))(t)
	if len(dk.Plaintext) != 32 {
		t.Fatalf("data key is %d bytes", len(dk.Plaintext))
	}
	if got := must(
		c.Decrypt(ctx, &kms.DecryptInput{CiphertextBlob: dk.CiphertextBlob}),
	)(
		t,
	).Plaintext; !bytes.Equal(
		got,
		dk.Plaintext,
	) {
		t.Fatal("data key ciphertext does not decrypt to its plaintext")
	}
	dkn := must(
		c.GenerateDataKeyWithoutPlaintext(
			ctx,
			&kms.GenerateDataKeyWithoutPlaintextInput{KeyId: k.KeyId, NumberOfBytes: aws.Int32(64)},
		),
	)(
		t,
	)
	if got := must(c.Decrypt(ctx, &kms.DecryptInput{CiphertextBlob: dkn.CiphertextBlob}))(t).Plaintext; len(got) != 64 {
		t.Fatalf("data key without plaintext decrypts to %d bytes", len(got))
	}
	if r := must(
		c.GenerateRandom(ctx, &kms.GenerateRandomInput{NumberOfBytes: aws.Int32(24)}),
	)(
		t,
	).Plaintext; len(
		r,
	) != 24 {
		t.Fatalf("random = %d bytes", len(r))
	}

	// Rotation: old ciphertexts still decrypt after new material.
	must(c.EnableKeyRotation(ctx, &kms.EnableKeyRotationInput{KeyId: k.KeyId, RotationPeriodInDays: aws.Int32(180)}))(t)
	st := must(c.GetKeyRotationStatus(ctx, &kms.GetKeyRotationStatusInput{KeyId: k.KeyId}))(t)
	if !st.KeyRotationEnabled || *st.RotationPeriodInDays != 180 {
		t.Fatalf("rotation status = %+v", st)
	}
	must(c.RotateKeyOnDemand(ctx, &kms.RotateKeyOnDemandInput{KeyId: k.KeyId}))(t)
	if got := must(
		c.Decrypt(ctx, &kms.DecryptInput{CiphertextBlob: enc.CiphertextBlob, EncryptionContext: ec}),
	)(
		t,
	).Plaintext; string(
		got,
	) != "secret" {
		t.Fatal("ciphertext from before rotation no longer decrypts")
	}
	if rs := must(c.ListKeyRotations(ctx, &kms.ListKeyRotationsInput{KeyId: k.KeyId}))(t).Rotations; len(rs) != 1 {
		t.Fatalf("rotations = %+v", rs)
	}

	// States: disabled keys refuse to work, pending deletion more so.
	must(c.DisableKey(ctx, &kms.DisableKeyInput{KeyId: k.KeyId}))(t)
	_, err = c.Encrypt(ctx, &kms.EncryptInput{KeyId: k.KeyId, Plaintext: []byte("x")})
	wantCode(t, err, "DisabledException")
	must(c.EnableKey(ctx, &kms.EnableKeyInput{KeyId: k.KeyId}))(t)
	del := must(
		c.ScheduleKeyDeletion(ctx, &kms.ScheduleKeyDeletionInput{KeyId: other.KeyId, PendingWindowInDays: aws.Int32(7)}),
	)(
		t,
	)
	if del.KeyState != kmstypes.KeyStatePendingDeletion || *del.PendingWindowInDays != 7 {
		t.Fatalf("schedule deletion = %+v", del)
	}
	_, err = c.Encrypt(ctx, &kms.EncryptInput{KeyId: other.KeyId, Plaintext: []byte("x")})
	wantCode(t, err, "KMSInvalidStateException")
	must(c.CancelKeyDeletion(ctx, &kms.CancelKeyDeletionInput{KeyId: other.KeyId}))(t)
	if st := must(
		c.DescribeKey(ctx, &kms.DescribeKeyInput{KeyId: other.KeyId}),
	)(
		t,
	).KeyMetadata.KeyState; st != kmstypes.KeyStateDisabled {
		t.Fatalf("after canceling deletion, state = %s, want Disabled", st)
	}

	// Aliases.
	_, err = c.CreateAlias(ctx, &kms.CreateAliasInput{AliasName: aws.String("alias/app"), TargetKeyId: other.KeyId})
	wantCode(t, err, "AlreadyExistsException")
	_, err = c.CreateAlias(ctx, &kms.CreateAliasInput{AliasName: aws.String("alias/aws/mine"), TargetKeyId: other.KeyId})
	wantCode(t, err, "NotAuthorizedException")
	_, err = c.CreateAlias(ctx, &kms.CreateAliasInput{AliasName: aws.String("app"), TargetKeyId: other.KeyId})
	wantCode(t, err, "InvalidAliasNameException")
	must(c.UpdateAlias(ctx, &kms.UpdateAliasInput{AliasName: aws.String("alias/app"), TargetKeyId: other.KeyId}))(t)
	as := must(c.ListAliases(ctx, &kms.ListAliasesInput{KeyId: other.KeyId}))(t).Aliases
	if len(as) != 1 || *as[0].AliasName != "alias/app" {
		t.Fatalf("aliases for other key = %+v", as)
	}
	must(c.DeleteAlias(ctx, &kms.DeleteAliasInput{AliasName: aws.String("alias/app")}))(t)
	_, err = c.DescribeKey(ctx, &kms.DescribeKeyInput{KeyId: aws.String("alias/app")})
	var nf *kmstypes.NotFoundException
	if !errors.As(err, &nf) {
		t.Fatalf("DescribeKey(deleted alias) = %v, want a NotFoundException", err)
	}

	// AWS managed keys appear on first use.
	managed := must(c.DescribeKey(ctx, &kms.DescribeKeyInput{KeyId: aws.String("alias/aws/s3")}))(t).KeyMetadata
	if managed.KeyManager != kmstypes.KeyManagerTypeAws {
		t.Fatalf("alias/aws/s3 key = %+v", managed)
	}
	_, err = c.DisableKey(ctx, &kms.DisableKeyInput{KeyId: managed.KeyId})
	wantCode(t, err, "AccessDeniedException")

	// Policies and tags.
	pol := must(c.GetKeyPolicy(ctx, &kms.GetKeyPolicyInput{KeyId: k.KeyId}))(t)
	if *pol.PolicyName != "default" || !bytes.Contains([]byte(*pol.Policy), []byte("arn:aws:iam::000000000000:root")) {
		t.Fatalf("default policy = %+v", pol)
	}
	newPolicy := `{"Version":"2012-10-17","Statement":[]}`
	must(c.PutKeyPolicy(ctx, &kms.PutKeyPolicyInput{KeyId: k.KeyId, Policy: aws.String(newPolicy)}))(t)
	if p := *must(c.GetKeyPolicy(ctx, &kms.GetKeyPolicyInput{KeyId: k.KeyId}))(t).Policy; p != newPolicy {
		t.Fatalf("policy = %s", p)
	}
	must(
		c.TagResource(
			ctx,
			&kms.TagResourceInput{
				KeyId: k.KeyId,
				Tags:  []kmstypes.Tag{{TagKey: aws.String("team"), TagValue: aws.String("core")}},
			},
		),
	)(
		t,
	)
	must(c.UntagResource(ctx, &kms.UntagResourceInput{KeyId: k.KeyId, TagKeys: []string{"env"}}))(t)
	tags := must(c.ListResourceTags(ctx, &kms.ListResourceTagsInput{KeyId: k.KeyId}))(t).Tags
	if len(tags) != 1 || *tags[0].TagKey != "team" {
		t.Fatalf("tags = %+v", tags)
	}

	// ListKeys, paged by the SDK's paginator: two customer keys and the
	// AWS managed one.
	n := 0
	for p := kms.NewListKeysPaginator(c, &kms.ListKeysInput{Limit: aws.Int32(1)}); p.HasMorePages(); {
		n += len(must(p.NextPage(ctx))(t).Keys)
	}
	if n != 3 {
		t.Fatalf("listed %d keys, want 3", n)
	}
	// Keys are regional.
	west := cfg.Copy()
	west.Region = "us-west-2"
	_, err = kms.NewFromConfig(west).DescribeKey(ctx, &kms.DescribeKeyInput{KeyId: k.KeyId})
	wantCode(t, err, "NotFoundException")
}

func TestKMSAsymmetric(t *testing.T) {
	cfg, _ := setup(t)
	c := kms.NewFromConfig(cfg)

	// RSA encryption: what the public key encrypts outside KMS, KMS decrypts.
	enc := newKey(
		t,
		c,
		&kms.CreateKeyInput{KeySpec: kmstypes.KeySpecRsa2048, KeyUsage: kmstypes.KeyUsageTypeEncryptDecrypt},
	)
	pubOut := must(c.GetPublicKey(ctx, &kms.GetPublicKeyInput{KeyId: enc.KeyId}))(t)
	parsed, err := x509.ParsePKIXPublicKey(pubOut.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	rsaPub, ok := parsed.(*rsa.PublicKey)
	if !ok || rsaPub.N.BitLen() != 2048 {
		t.Fatalf("public key = %T", parsed)
	}
	ct, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, rsaPub, []byte("hello"), nil)
	if err != nil {
		t.Fatal(err)
	}
	dec := must(c.Decrypt(ctx, &kms.DecryptInput{
		KeyId: enc.KeyId, CiphertextBlob: ct, EncryptionAlgorithm: kmstypes.EncryptionAlgorithmSpecRsaesOaepSha256,
	}))(t)
	if string(dec.Plaintext) != "hello" {
		t.Fatalf("RSA decrypt = %q", dec.Plaintext)
	}
	_, err = c.Encrypt(ctx, &kms.EncryptInput{KeyId: enc.KeyId, Plaintext: []byte("x")})
	wantCode(t, err, "ValidationException") // an RSA key needs its algorithm named

	// RSA signing: KMS's signatures verify with crypto/rsa.
	signer := newKey(
		t,
		c,
		&kms.CreateKeyInput{KeySpec: kmstypes.KeySpecRsa2048, KeyUsage: kmstypes.KeyUsageTypeSignVerify},
	)
	der := must(c.GetPublicKey(ctx, &kms.GetPublicKeyInput{KeyId: signer.KeyId}))(t).PublicKey
	parsed, err = x509.ParsePKIXPublicKey(der)
	if err != nil {
		t.Fatal(err)
	}
	signerPub, ok := parsed.(*rsa.PublicKey)
	if !ok {
		t.Fatalf("signing public key = %T", parsed)
	}
	msg := []byte("the message")
	digest := sha256.Sum256(msg)
	pss := must(
		c.Sign(
			ctx,
			&kms.SignInput{KeyId: signer.KeyId, Message: msg, SigningAlgorithm: kmstypes.SigningAlgorithmSpecRsassaPssSha256},
		),
	)(
		t,
	).Signature
	if verr := rsa.VerifyPSS(
		signerPub,
		crypto.SHA256,
		digest[:],
		pss,
		&rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash},
	); verr != nil {
		t.Fatalf("PSS signature does not verify with crypto/rsa: %v", verr)
	}
	pkcs := must(c.Sign(ctx, &kms.SignInput{
		KeyId: signer.KeyId, Message: digest[:], MessageType: kmstypes.MessageTypeDigest,
		SigningAlgorithm: kmstypes.SigningAlgorithmSpecRsassaPkcs1V15Sha256,
	}))(t).Signature
	if verr := rsa.VerifyPKCS1v15(signerPub, crypto.SHA256, digest[:], pkcs); verr != nil {
		t.Fatalf("PKCS#1 v1.5 signature does not verify with crypto/rsa: %v", verr)
	}
	v := must(
		c.Verify(
			ctx,
			&kms.VerifyInput{
				KeyId:            signer.KeyId,
				Message:          msg,
				Signature:        pss,
				SigningAlgorithm: kmstypes.SigningAlgorithmSpecRsassaPssSha256,
			},
		),
	)(
		t,
	)
	if !v.SignatureValid {
		t.Fatal("KMS rejects its own signature")
	}
	_, err = c.Verify(
		ctx,
		&kms.VerifyInput{
			KeyId:            signer.KeyId,
			Message:          []byte("another"),
			Signature:        pss,
			SigningAlgorithm: kmstypes.SigningAlgorithmSpecRsassaPssSha256,
		},
	)
	wantCode(t, err, "KMSInvalidSignatureException")
	_, err = c.Encrypt(ctx, &kms.EncryptInput{KeyId: signer.KeyId, Plaintext: []byte("x")})
	wantCode(t, err, "InvalidKeyUsageException")

	// ECDSA: DER signatures that crypto/ecdsa verifies.
	ec := newKey(
		t,
		c,
		&kms.CreateKeyInput{KeySpec: kmstypes.KeySpecEccNistP256, KeyUsage: kmstypes.KeyUsageTypeSignVerify},
	)
	der = must(c.GetPublicKey(ctx, &kms.GetPublicKeyInput{KeyId: ec.KeyId}))(t).PublicKey
	parsed, err = x509.ParsePKIXPublicKey(der)
	if err != nil {
		t.Fatal(err)
	}
	ecPub, ok := parsed.(*ecdsa.PublicKey)
	if !ok {
		t.Fatalf("EC public key = %T", parsed)
	}
	sig := must(
		c.Sign(
			ctx,
			&kms.SignInput{KeyId: ec.KeyId, Message: msg, SigningAlgorithm: kmstypes.SigningAlgorithmSpecEcdsaSha256},
		),
	)(
		t,
	).Signature
	if !ecdsa.VerifyASN1(ecPub, digest[:], sig) {
		t.Fatal("ECDSA signature does not verify with crypto/ecdsa")
	}
	_, err = c.Sign(
		ctx,
		&kms.SignInput{KeyId: ec.KeyId, Message: msg, SigningAlgorithm: kmstypes.SigningAlgorithmSpecRsassaPssSha256},
	)
	wantCode(t, err, "InvalidKeyUsageException")
	_, err = c.CreateKey(
		ctx,
		&kms.CreateKeyInput{KeySpec: kmstypes.KeySpecEccNistP256, KeyUsage: kmstypes.KeyUsageTypeEncryptDecrypt},
	)
	wantCode(t, err, "ValidationException")

	// HMAC.
	hk := newKey(
		t,
		c,
		&kms.CreateKeyInput{KeySpec: kmstypes.KeySpecHmac256, KeyUsage: kmstypes.KeyUsageTypeGenerateVerifyMac},
	)
	mac := must(
		c.GenerateMac(
			ctx,
			&kms.GenerateMacInput{KeyId: hk.KeyId, Message: msg, MacAlgorithm: kmstypes.MacAlgorithmSpecHmacSha256},
		),
	)(
		t,
	).Mac
	if len(mac) != 32 {
		t.Fatalf("HMAC-SHA-256 is %d bytes", len(mac))
	}
	if !must(
		c.VerifyMac(
			ctx,
			&kms.VerifyMacInput{KeyId: hk.KeyId, Message: msg, Mac: mac, MacAlgorithm: kmstypes.MacAlgorithmSpecHmacSha256},
		),
	)(
		t,
	).MacValid {
		t.Fatal("KMS rejects its own MAC")
	}
	_, err = c.VerifyMac(
		ctx,
		&kms.VerifyMacInput{
			KeyId:        hk.KeyId,
			Message:      []byte("another"),
			Mac:          mac,
			MacAlgorithm: kmstypes.MacAlgorithmSpecHmacSha256,
		},
	)
	wantCode(t, err, "KMSInvalidMacException")

	sym := newKey(t, c, &kms.CreateKeyInput{})
	_, err = c.GetPublicKey(ctx, &kms.GetPublicKeyInput{KeyId: sym.KeyId})
	wantCode(t, err, "UnsupportedOperationException")
	_, err = c.EnableKeyRotation(ctx, &kms.EnableKeyRotationInput{KeyId: signer.KeyId})
	wantCode(t, err, "UnsupportedOperationException")
}

func TestKMSGrants(t *testing.T) {
	cfg, _ := setup(t)
	c := kms.NewFromConfig(cfg)
	k := newKey(t, c, &kms.CreateKeyInput{})
	grantee := "arn:aws:iam::000000000000:role/app"
	retirer := "arn:aws:iam::000000000000:role/ops"

	g := must(c.CreateGrant(ctx, &kms.CreateGrantInput{
		KeyId: k.KeyId, GranteePrincipal: aws.String(grantee), RetiringPrincipal: aws.String(retirer),
		Operations: []kmstypes.GrantOperation{kmstypes.GrantOperationDecrypt, kmstypes.GrantOperationEncrypt},
		Name:       aws.String("app"),
	}))(t)
	if len(*g.GrantId) != 64 || *g.GrantToken == "" {
		t.Fatalf("grant = %+v", g)
	}
	again := must(c.CreateGrant(ctx, &kms.CreateGrantInput{
		KeyId: k.KeyId, GranteePrincipal: aws.String(grantee),
		Operations: []kmstypes.GrantOperation{kmstypes.GrantOperationDecrypt, kmstypes.GrantOperationEncrypt},
		Name:       aws.String("app"),
	}))(t)
	if *again.GrantId != *g.GrantId {
		t.Fatal("CreateGrant with the same name and terms made a second grant")
	}
	second := must(c.CreateGrant(ctx, &kms.CreateGrantInput{
		KeyId: k.KeyId, GranteePrincipal: aws.String(grantee),
		Operations: []kmstypes.GrantOperation{kmstypes.GrantOperationGenerateDataKey},
	}))(t)

	gs := must(c.ListGrants(ctx, &kms.ListGrantsInput{KeyId: k.KeyId}))(t).Grants
	if len(gs) != 2 || *gs[0].GranteePrincipal != grantee || len(gs[0].Operations) != 2 || *gs[0].KeyId != *k.Arn {
		t.Fatalf("grants = %+v", gs)
	}
	ret := must(
		c.ListRetirableGrants(ctx, &kms.ListRetirableGrantsInput{RetiringPrincipal: aws.String(retirer)}),
	)(
		t,
	).Grants
	if len(ret) != 1 || *ret[0].GrantId != *g.GrantId {
		t.Fatalf("retirable grants = %+v", ret)
	}

	must(c.RetireGrant(ctx, &kms.RetireGrantInput{GrantToken: g.GrantToken}))(t)
	_, err := c.RetireGrant(ctx, &kms.RetireGrantInput{GrantToken: g.GrantToken})
	wantCode(t, err, "InvalidGrantTokenException")
	must(c.RevokeGrant(ctx, &kms.RevokeGrantInput{KeyId: k.KeyId, GrantId: second.GrantId}))(t)
	_, err = c.RevokeGrant(ctx, &kms.RevokeGrantInput{KeyId: k.KeyId, GrantId: second.GrantId})
	wantCode(t, err, "NotFoundException")
	if gs := must(c.ListGrants(ctx, &kms.ListGrantsInput{KeyId: k.KeyId}))(t).Grants; len(gs) != 0 {
		t.Fatalf("grants after retire and revoke = %+v", gs)
	}
	_, err = c.CreateGrant(ctx, &kms.CreateGrantInput{
		KeyId: k.KeyId, GranteePrincipal: aws.String(grantee), Operations: []kmstypes.GrantOperation{"Teleport"},
	})
	wantCode(t, err, "ValidationException")
}
