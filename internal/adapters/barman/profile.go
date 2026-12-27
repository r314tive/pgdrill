package barman

import (
	"fmt"
	"strings"
	"time"
)

type Profile string

const (
	ProfileModernJSON           Profile = "modern_json"
	ProfileLegacy24RecoveryOnly Profile = "legacy_2_4_recovery_only"
)

func (p Profile) Normalized() Profile {
	if strings.TrimSpace(string(p)) == "" {
		return ProfileModernJSON
	}
	return Profile(strings.TrimSpace(string(p)))
}

func (p Profile) Validate(listTimeZone string) error {
	p = p.Normalized()
	timeZone := strings.TrimSpace(listTimeZone)

	switch p {
	case ProfileModernJSON:
		if timeZone != "" {
			return fmt.Errorf("barman list time zone is valid only for profile %q", ProfileLegacy24RecoveryOnly)
		}
		return nil
	case ProfileLegacy24RecoveryOnly:
		if timeZone == "" {
			return fmt.Errorf("barman list time zone is required for profile %q", p)
		}
		if _, err := time.LoadLocation(timeZone); err != nil {
			return fmt.Errorf("load barman list time zone %q: %w", timeZone, err)
		}
		return nil
	default:
		return fmt.Errorf("unsupported barman profile %q", p)
	}
}
