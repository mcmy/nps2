// Package webbase separates the decoded path used by Beego routers from the
// escaped URL prefix sent to browsers. Both are fixed when routes are registered.
package webbase

import (
	"fmt"
	"net/url"
	"strings"
	"unicode"
)

var Route, URL string

func Configure(raw string) error {
	raw = strings.TrimRight(raw, "/")
	if raw == "" {
		Route, URL = "", ""
		return nil
	}
	if !strings.HasPrefix(raw, "/") || strings.ContainsAny(raw, "?#") {
		return fmt.Errorf("web_base_url must be an absolute URL path: %q", raw)
	}
	segments := strings.Split(raw[1:], "/")
	for i, segment := range segments {
		decoded, err := url.PathUnescape(segment)
		if err != nil || decoded == "" || decoded == "." || decoded == ".." || strings.ContainsAny(decoded, "/\\:*") || strings.IndexFunc(decoded, unicode.IsControl) >= 0 {
			return fmt.Errorf("invalid web_base_url segment %q", segment)
		}
		segments[i] = decoded
	}
	route := "/" + strings.Join(segments, "/")
	if strings.HasPrefix(route, "/ ") || strings.HasSuffix(route, " ") {
		return fmt.Errorf("web_base_url cannot begin or end with a path space: %q", raw)
	}
	Route = route
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	URL = "/" + strings.Join(segments, "/")
	return nil
}
