package central

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
)

func TestCDSETokenCachesAndRefreshes(t *testing.T) {
	var grants []string
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodPost || request.URL.String() != cdseTokenEndpoint || request.ParseForm() != nil || request.Form.Get("client_id") != "cdse-public" {
			t.Fatal("invalid CDSE token exchange")
		}
		grant := request.Form.Get("grant_type")
		grants = append(grants, grant)
		switch grant {
		case "password":
			if request.Form.Get("username") != "fixture-user" || request.Form.Get("password") != "fixture-password" {
				t.Fatal("credentials did not reach the official token endpoint")
			}
			return reply(200, `{"access_token":"initial-fixture","refresh_token":"refresh-fixture","expires_in":600}`), nil
		case "refresh_token":
			if request.Form.Get("password") != "" || request.Form.Get("refresh_token") != "refresh-fixture" {
				t.Fatal("refresh used the wrong credentials")
			}
			return reply(200, `{"access_token":"renewed-fixture","refresh_token":"new-refresh-fixture","expires_in":600}`), nil
		default:
			t.Fatalf("unexpected grant %q", grant)
			return nil, nil
		}
	})}
	a := newCDSEToken(client, Secret{Username: "fixture-user", Password: "fixture-password"})
	for _, want := range []string{"initial-fixture", "initial-fixture", "renewed-fixture"} {
		if want == "renewed-fixture" {
			a.expiresAt = time.Now()
		}
		req := httptest.NewRequest(http.MethodGet, sourceaccess.CDSEProductURL("4f9ed168-755a-429b-851c-a397b0061d02"), nil)
		if err := a.Authorize(t.Context(), req); err != nil || req.Header.Get("Authorization") != "Bearer "+want {
			t.Fatalf("incorrect authorization for %s: %v", want, err)
		}
	}
	if strings.Join(grants, ",") != "password,refresh_token" {
		t.Fatalf("unexpected token exchanges: %v", grants)
	}
}

func TestSentinelGatewayFollowsOnlyTheOfficialProductRedirect(t *testing.T) {
	url := sourceaccess.CDSEProductURL("4f9ed168-755a-429b-851c-a397b0061d02")
	for _, tc := range []struct {
		host string
		want int
	}{
		{sourceaccess.CDSEZipperHost, http.StatusPartialContent},
		{"fixture.s3.amazonaws.com", http.StatusBadGateway},
	} {
		t.Run(tc.host, func(t *testing.T) {
			s := testStore(t)
			addAccount(t, s, "sentinel", "cdse", Secret{Username: "fixture-user", Password: "fixture-password"})
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.String() {
				case cdseTokenEndpoint:
					return reply(200, `{"access_token":"fixture-cdse","expires_in":600}`), nil
				case url:
					if r.Header.Get("Authorization") != "Bearer fixture-cdse" {
						t.Fatal("download is missing the CDSE token")
					}
					response := reply(http.StatusTemporaryRedirect, "")
					response.Header.Set("Location", strings.Replace(url, sourceaccess.CDSEDownloadHost, tc.host, 1))
					return response, nil
				}
				if r.URL.Hostname() != sourceaccess.CDSEZipperHost || r.Header.Get("Authorization") != "Bearer fixture-cdse" || r.Header.Get("Range") != "bytes=3-5" {
					t.Fatal("unsafe redirect or missing resume headers")
				}
				response := reply(http.StatusPartialContent, "abc")
				response.Header.Set("Content-Range", "bytes 3-5/6")
				return response, nil
			})}
			service := NewService(s, client)
			body, _ := json.Marshal(map[string]string{"source_id": "sentinel", "url": url, "range": "bytes=3-5"})
			recorder := httptest.NewRecorder()
			service.Gateway().ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/fetch", strings.NewReader(string(body))))
			if recorder.Code != tc.want || (tc.want == http.StatusPartialContent && recorder.Header().Get("Content-Range") != "bytes 3-5/6") {
				t.Fatalf("unexpected gateway response: %d %s", recorder.Code, recorder.Body.String())
			}
		})
	}
}
