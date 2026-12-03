package config

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

func NormalizeRoutePathPrefix(path string) string {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if !strings.HasSuffix(path, "/") {
		path += "/"
	}
	return path
}

func ValidateRoutePathPrefix(path string) error {
	if !utf8.ValidString(path) || len(path) > 256 {
		return errors.New("must be valid UTF-8 and at most 256 bytes")
	}
	if path == "/" {
		return nil
	}
	if !strings.HasPrefix(path, "/") || !strings.HasSuffix(path, "/") || strings.Contains(path, "//") {
		return errors.New("must be a normalized path prefix with no empty segments")
	}
	for _, r := range path {
		if strings.ContainsRune(":*?#%\\", r) || unicode.IsControl(r) || unicode.IsSpace(r) {
			return errors.New("contains a reserved route character or whitespace")
		}
	}
	for _, segment := range strings.Split(strings.Trim(path, "/"), "/") {
		if segment == "." || segment == ".." {
			return errors.New("must not contain dot segments")
		}
	}
	return nil
}
