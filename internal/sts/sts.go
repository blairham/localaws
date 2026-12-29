// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package sts emulates AWS STS: who the caller is, and temporary credentials
// for roles and sessions. The credentials are fake and every caller is the
// account's root unless it presents a key STS issued.
package sts

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

const keyAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"

// Service is the STS emulator.
type Service struct {
	awsproto.QueryService
	mu       sync.Mutex
	sessions map[string]string // access key -> assumed-role ARN
}

// New returns an STS emulator.
func New() *Service {
	s := &Service{sessions: map[string]string{}}
	s.QueryService = awsproto.QueryService{
		XMLNS: "https://sts.amazonaws.com/doc/2011-06-15/",
		Ops: map[string]awsproto.QueryOp{
			"GetCallerIdentity":         s.getCallerIdentity,
			"AssumeRole":                s.assumeRole,
			"AssumeRoleWithWebIdentity": s.assumeRole,
			"GetSessionToken":           s.getSessionToken,
		},
	}
	return s
}

type credentials struct {
	AccessKeyID     string `xml:"AccessKeyId"`
	SecretAccessKey string `xml:"SecretAccessKey"`
	SessionToken    string `xml:"SessionToken"`
	Expiration      string `xml:"Expiration"`
}

func (s *Service) newCredentials(seconds int) credentials {
	return credentials{
		AccessKeyID:     "ASIA" + awsproto.RandomString(16, keyAlphabet),
		SecretAccessKey: awsproto.RandomString(40, keyAlphabet+"abcdefghijklmnopqrstuvwxyz"),
		SessionToken:    "FQoGZXIvYXdzE" + awsproto.RandomString(120, keyAlphabet+"abcdefghijklmnopqrstuvwxyz"),
		Expiration:      time.Now().UTC().Add(time.Duration(seconds) * time.Second).Format(time.RFC3339),
	}
}

func duration(r *http.Request) int {
	if d, err := strconv.Atoi(r.Form.Get("DurationSeconds")); err == nil && d > 0 {
		return d
	}
	return 3600
}

func (s *Service) getCallerIdentity(r *http.Request) (any, error) {
	type result struct {
		UserID  string `xml:"UserId"`
		Account string `xml:"Account"`
		Arn     string `xml:"Arn"`
	}
	s.mu.Lock()
	arn, ok := s.sessions[awsproto.AccessKey(r)]
	s.mu.Unlock()
	if ok {
		return result{
			UserID:  "AROA" + awsproto.RandomString(17, keyAlphabet) + ":" + arn[strings.LastIndexByte(arn, '/')+1:],
			Account: awsproto.AccountID,
			Arn:     arn,
		}, nil
	}
	return result{
		UserID:  awsproto.AccountID,
		Account: awsproto.AccountID,
		Arn:     "arn:aws:iam::" + awsproto.AccountID + ":root",
	}, nil
}

func (s *Service) assumeRole(r *http.Request) (any, error) {
	roleARN := r.Form.Get("RoleArn")
	session := r.Form.Get("RoleSessionName")
	if roleARN == "" || session == "" {
		return nil, awsproto.Validation("RoleArn and RoleSessionName are required")
	}
	role := roleARN[strings.LastIndexByte(roleARN, '/')+1:]
	assumed := "arn:aws:sts::" + awsproto.AccountID + ":assumed-role/" + role + "/" + session
	creds := s.newCredentials(duration(r))
	s.mu.Lock()
	s.sessions[creds.AccessKeyID] = assumed
	s.mu.Unlock()
	type user struct {
		AssumedRoleID string `xml:"AssumedRoleId"`
		Arn           string `xml:"Arn"`
	}
	return struct {
		Credentials     credentials `xml:"Credentials"`
		AssumedRoleUser user        `xml:"AssumedRoleUser"`
		PackedPolicy    int         `xml:"PackedPolicySize"`
	}{creds, user{"AROA" + awsproto.RandomString(17, keyAlphabet) + ":" + session, assumed}, 0}, nil
}

func (s *Service) getSessionToken(r *http.Request) (any, error) {
	return struct {
		Credentials credentials `xml:"Credentials"`
	}{s.newCredentials(duration(r))}, nil
}
