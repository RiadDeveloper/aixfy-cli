package utils

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// ReproducibleTime returns the single fixed timestamp Aixfy stamps on
// every file it writes into a build artifact (.aix, jars), so two builds
// of the same sources produce byte-identical output.
//
// The standard SOURCE_DATE_EPOCH environment variable (seconds since the
// Unix epoch) wins when it is set and falls inside the range zip files
// can represent (1980-01-01 .. 2107-12-31). Otherwise the zip epoch
// 1980-01-01 is used. Never use time.Now() for artifact timestamps:
// a build timestamp inside components.json or a jar entry is enough to
// make every build different.
func ReproducibleTime() time.Time {
	epoch := time.Date(1980, time.January, 1, 0, 0, 0, 0, time.UTC)
	if v := strings.TrimSpace(os.Getenv("SOURCE_DATE_EPOCH")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			t := time.Unix(n, 0).UTC()
			if !t.Before(epoch) && t.Year() <= 2107 {
				return t
			}
		}
	}
	return epoch
}
