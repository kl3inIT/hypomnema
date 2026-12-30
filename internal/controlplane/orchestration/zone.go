package orchestration

import (
	"fmt"
	"strings"
	"time"
)

// zoneNameMax bounds a zone's name (the longest IANA names are about 30).
const zoneNameMax = 64

// ZoneNamed is the zone named, or fallback when none is named (nil: UTC). A name that is not an IANA zone is
// invalid.
func ZoneNamed(name string, fallback *time.Location) (*time.Location, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		if fallback == nil {
			return time.UTC, nil
		}

		return fallback, nil
	}

	if len(name) > zoneNameMax || strings.HasPrefix(name, "/") || strings.Contains(name, "..") {
		return nil, fmt.Errorf("%w: %q is not a time zone, such as Asia/Ho_Chi_Minh", ErrInvalid, name)
	}

	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("%w: %q is not a time zone, such as Asia/Ho_Chi_Minh", ErrInvalid, name)
	}

	return loc, nil
}
