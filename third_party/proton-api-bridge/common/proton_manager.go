package common

import (
	"github.com/henrybear327/go-proton-api"
	"net/http"
)

func getProtonManager(appVersion string, userAgent string, transport http.RoundTripper) *proton.Manager {
	/* Notes on API calls: if the app version is not specified, the api calls will be rejected. */
	options := []proton.Option{
		proton.WithAppVersion(appVersion),
		proton.WithUserAgent(userAgent),
	}
	if transport != nil {
		options = append(options, proton.WithTransport(transport))
	}
	m := proton.New(options...)

	return m
}
