package webbase

import "testing"

func TestConfigure(t *testing.T) {
	t.Cleanup(func() { _ = Configure("") })
	for _, tc := range []struct {
		config, route, url string
	}{
		{"", "", ""},
		{"/", "", ""},
		{"/nps/", "/nps", "/nps"},
		{"/ops%20panel", "/ops panel", "/ops%20panel"},
		{"/控制台/ops%2520panel", "/控制台/ops%20panel", "/%E6%8E%A7%E5%88%B6%E5%8F%B0/ops%2520panel"},
	} {
		if err := Configure(tc.config); err != nil || Route != tc.route || URL != tc.url {
			t.Errorf("Configure(%q) = %q, %q, %v, want %q, %q", tc.config, Route, URL, err, tc.route, tc.url)
		}
	}
	for _, path := range []string{"/bad%zz", "/one%2Ftwo", "/one%5Ctwo", "/one/%2e%2e", "//host", "/%20", "/nps%20", "nps?x=y", "/nps#fragment", "/:id", "/*"} {
		if err := Configure(path); err == nil {
			t.Errorf("Configure(%q) accepted an invalid path", path)
		}
	}
}
