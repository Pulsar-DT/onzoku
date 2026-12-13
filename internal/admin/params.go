package admin

import (
	"strconv"
)

// InvalidParam is the pure-logic error that maps to Subsonic error code 10 (missing or bad parameter).
type InvalidParam struct{ What string }

func (e InvalidParam) Error() string { return "invalid parameter: " + e.What }

// Action validates the `action` param against the allowed set.
func Action(action string, allowed ...string) (string, error) {
	for _, a := range allowed {
		if action == a {
			return a, nil
		}
	}
	return "", InvalidParam{"action"}
}

// OptionalID parses an optional positive-id param: "" → 0, n > 0 → n.
func OptionalID(value string) (int, error) {
	if value == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n <= 0 {
		return 0, InvalidParam{"id"}
	}
	return n, nil
}

// RequiredID parses a required positive-id param.
func RequiredID(value string) (int, error) {
	n, err := strconv.Atoi(value)
	if err != nil || n <= 0 {
		return 0, InvalidParam{"id"}
	}
	return n, nil
}

// Bool parses a 0|1 param.
func Bool(name, value string) (bool, error) {
	switch value {
	case "1", "true":
		return true, nil
	case "0", "false", "":
		return false, nil
	default:
		return false, InvalidParam{name}
	}
}

// BitRate parses a kbps param: "" → 0 (copy), n >= 0.
func BitRate(value string) (int, error) {
	if value == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 {
		return 0, InvalidParam{"bitrate"}
	}
	return n, nil
}
