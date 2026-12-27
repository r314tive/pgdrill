package release

import "github.com/r314tive/pgdrill/internal/version"

func ValidateVersion(value string) error {
	return version.Validate(value)
}
