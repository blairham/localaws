// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package awsproto

import (
	"crypto/sha256"
	"strings"
)

// DNSHash is the account-and-region part of an AWS endpoint name (RDS's
// <id>.<hash>.<region>.rds.amazonaws.com), n lowercase letters and digits.
// AWS assigns one per account and region; this one is derived from seed
// (the service and region), so it is the same on every install.
func DNSHash(seed string, n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	sum := sha256.Sum256([]byte(AccountID + "/" + seed))
	out := make([]byte, min(n, len(sum)))
	for i := range out {
		out[i] = alphabet[int(sum[i])%len(alphabet)]
	}
	// An endpoint label starts with a letter.
	out[0] = alphabet[int(sum[0])%26]
	return string(out)
}

// regionWords are the shortened words of a region's name, as ElastiCache's
// endpoints spell it: us-east-1 is use1, ap-southeast-2 apse2.
var regionWords = map[string]string{
	"east": "e", "west": "w", "north": "n", "south": "s", "central": "c",
	"northeast": "ne", "northwest": "nw", "southeast": "se", "southwest": "sw",
}

// RegionShort is a region's short name (use1, euw2, apse1).
func RegionShort(region string) string {
	parts := strings.Split(region, "-")
	if len(parts) < 3 {
		return strings.ReplaceAll(region, "-", "")
	}
	var b strings.Builder
	b.WriteString(parts[0])
	for _, p := range parts[1 : len(parts)-1] {
		if w, ok := regionWords[p]; ok {
			b.WriteString(w)
		} else {
			b.WriteString(p)
		}
	}
	b.WriteString(parts[len(parts)-1])
	return b.String()
}
