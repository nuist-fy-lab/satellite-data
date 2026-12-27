package maapbaseline

import (
	"errors"
	"net/http"
	"testing"
)

type routeFunc func(*http.Request) (*http.Response, error)

func (f routeFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTimelineUsesTheEarthCARERoute(t *testing.T) {
	down := errors.New("east-hpc unavailable")
	calls := 0
	route := &http.Client{Transport: routeFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != URL {
			t.Errorf("unexpected request %s", r.URL)
		}
		return nil, down
	})}
	var feed Feed
	var v validator
	if err := feed.refresh(t.Context(), feedClient(route), &v); !errors.Is(err, down) || calls != 1 {
		t.Fatalf("timeline bypassed its route: %d calls, %v", calls, err)
	}
	if client := feedClient(route); client.Timeout == 0 || client.CheckRedirect == nil || route.CheckRedirect != nil {
		t.Fatal("the shared client must keep its own limits")
	}
	if feedClient(nil).Transport != nil {
		t.Fatal("an unconfigured site must use the process default")
	}
}
