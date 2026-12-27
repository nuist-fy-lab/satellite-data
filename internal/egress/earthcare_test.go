package egress

import (
	"net/http"
	"testing"
)

func TestEarthCARECatalogueUsesOnlyEastHPC(t *testing.T) {
	proxyFor := func(c *Config) (string, error) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, "https://catalog.maap.eo.esa.int/catalogue/search", nil)
		if err != nil {
			t.Fatal(err)
		}
		target, err := c.EarthCAREClient().Transport.(*http.Transport).Proxy(req)
		if err != nil {
			return "", err
		}
		return target.String(), nil
	}
	// The process-wide proxy must not leak into the fixed route.
	t.Setenv("HTTPS_PROXY", "socks5h://127.0.0.1:14880")
	direct := Route{ID: "direct", Proxy: "socks5://127.0.0.1:14880", PublicIP: "203.0.113.1"}
	fixed := Route{ID: earthcareRoute, Proxy: "socks5://127.0.0.1:17985", PublicIP: "203.0.113.2"}
	if got, err := proxyFor(&Config{Routes: []Route{direct, fixed}}); err != nil || got != fixed.Proxy {
		t.Fatalf("catalogue proxy %q %v", got, err)
	}
	if got, err := proxyFor(&Config{Routes: []Route{direct}}); err == nil {
		t.Fatalf("fell back to %q without east-hpc", got)
	}
	for _, route := range []Route{direct, fixed} {
		if routeAllowedForSource("earthcare", route) != (route.ID == earthcareRoute) {
			t.Fatalf("download and catalogue routes differ for %s", route.ID)
		}
	}
	var unset *Config
	if unset.EarthCAREClient() != nil {
		t.Fatal("unconfigured site must keep the provider default")
	}
}
