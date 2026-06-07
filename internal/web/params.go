package web

import (
	"errors"
	"strconv"
	"time"
)

// ParseRFC3339 validates that s is a non-empty RFC3339 timestamp. Returns
// the original string on success (stored as text, no conversion needed)
// or an error suitable for a 400 response. Empty string is valid (no filter).
func ParseRFC3339(name, s string) (string, error) {
	if s == "" {
		return "", nil
	}
	if _, err := time.Parse(time.RFC3339, s); err != nil {
		return "", err
	}
	return s, nil
}

// ParsePositiveInt parses s as a non-negative integer. Empty s returns
// fallback. Values exceeding maxValue are clamped to maxValue when maxValue>0.
// Negative values return an error.
func ParsePositiveInt(s string, fallback, maxValue int) (int, error) {
	if s == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, err
	}
	if n < 0 {
		return 0, errors.New("must be >= 0")
	}
	if maxValue > 0 && n > maxValue {
		n = maxValue
	}
	return n, nil
}

// ParseNonNegativeInt64 parses s as a non-negative int64. Empty s returns
// fallback. Negative values return an error.
func ParseNonNegativeInt64(s string, fallback int64) (int64, error) {
	if s == "" {
		return fallback, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, err
	}
	if n < 0 {
		return 0, errors.New("must be >= 0")
	}
	return n, nil
}
