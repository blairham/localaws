// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package docker

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/localcloud-io/localcloud-aws/internal/engines"
)

// The images that stand in for each engine version, pinned to the official
// images' tags kind-aws's version tables pin (addons/config: rdspostgres.go,
// elasticache.go, msk.go).

// postgresImages are the official postgres images by major version: an
// RDS minor ("16.9") runs its major's pinned image.
var postgresImages = map[string]string{
	"14": "postgres:14.25",
	"15": "postgres:15.20",
	"16": "postgres:16.16",
	"17": "postgres:17.12",
	"18": "postgres:18.7",
}

// cacheImages are the official images for each ElastiCache engine version.
// Valkey 8.2 runs 8.1's image, as kind-aws does; Redis OSS 7.1 runs 7.0's,
// the last Redis OSS release ElastiCache's 7.1 corresponds to.
var cacheImages = map[engines.Kind]map[string]string{
	engines.Valkey: {
		"7.2": "valkey/valkey:7.2.17",
		"8.0": "valkey/valkey:8.0.14",
		"8.1": "valkey/valkey:8.1.13",
		"8.2": "valkey/valkey:8.1.13",
		"9.0": "valkey/valkey:9.0.9",
		"9.1": "valkey/valkey:9.1.5",
		"9.2": "valkey/valkey:9.2.2",
	},
	engines.Redis: {
		"4.0.10": "redis:4.0.14",
		"5.0.6":  "redis:5.0.14",
		"6.0":    "redis:6.0.20",
		"6.2":    "redis:6.2.24",
		"6.x":    "redis:6.2.24",
		"7.0":    "redis:7.0.15",
		"7.1":    "redis:7.0.15",
	},
}

// kafkaImages are the official apache/kafka images (KRaft only) for each
// MSK version, the newest patch of its line. MSK's ZooKeeper and KRaft
// spellings run the same image; 3.6.0 and 3.7.x, past MSK's end of
// support, have none.
var kafkaImages = map[string]string{
	"3.8.x":       "apache/kafka:3.8.1",
	"3.8.x.kraft": "apache/kafka:3.8.1",
	"3.9.x":       "apache/kafka:3.9.2",
	"3.9.x.kraft": "apache/kafka:3.9.2",
	"4.0.x.kraft": "apache/kafka:4.0.2",
	"4.1.x.kraft": "apache/kafka:4.1.2",
	"4.2.x.kraft": "apache/kafka:4.2.2",
}

var mysqlVersion = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// imageFor is the image spec's engine runs.
func imageFor(spec engines.Spec) (string, error) {
	var image string
	switch spec.Kind {
	case engines.Postgres:
		major, _, _ := strings.Cut(spec.Version, ".")
		image = postgresImages[major]
	case engines.MySQL:
		if mysqlVersion.MatchString(spec.Version) {
			image = "mysql:" + spec.Version
		}
	case engines.Valkey, engines.Redis:
		image = cacheImages[spec.Kind][spec.Version]
	case engines.Kafka:
		image = kafkaImages[spec.Version]
	default:
		return "", fmt.Errorf("%w: engine %q", engines.ErrUnsupported, spec.Kind)
	}
	if image == "" {
		return "", fmt.Errorf(
			"%w: the Docker engine driver has no image for %s %s",
			engines.ErrUnsupported,
			spec.Kind,
			spec.Version,
		)
	}
	return image, nil
}

// postgresMajor is a postgres image's major version, or 0.
func postgresMajor(image string) int {
	_, tag, _ := strings.Cut(image, ":")
	major, _, _ := strings.Cut(tag, ".")
	n, _ := strconv.Atoi(major) //nolint:errcheck // zero for a tag that is not a version
	return n
}

// enginePort is the port the engine listens on in its container.
func enginePort(k engines.Kind) int {
	switch k {
	case engines.Postgres:
		return 5432
	case engines.MySQL:
		return 3306
	case engines.Kafka:
		return 9092
	}
	return 6379
}
