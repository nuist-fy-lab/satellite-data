package central

import (
	"context"
	"net/http"
)

type copernicusAuthorizer struct{ token, host string }

func (c *copernicusAuthorizer) Authorize(_ context.Context, req *http.Request) error {
	if c.token == "" {
		return ErrNoRoute
	}
	if req.URL.Scheme != "https" || req.URL.Host != c.host {
		return &CredentialError{Detail: "Copernicus credential is restricted to its official API"}
	}
	req.Header.Set("PRIVATE-TOKEN", c.token)
	return nil
}
