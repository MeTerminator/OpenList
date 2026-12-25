package authn

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/gin-gonic/gin"
	"github.com/go-webauthn/webauthn/webauthn"
)

func NewAuthnInstance(c *gin.Context) (*webauthn.WebAuthn, error) {
	rpID, rpOrigins, err := resolveWebAuthnConfig(
		conf.GetApiUrl(c.Request.Context()),
		setting.GetStr(conf.WebauthnRPID),
		setting.GetStr(conf.WebauthnRPOrigins),
	)
	if err != nil {
		return nil, err
	}

	return webauthn.New(&webauthn.Config{
		RPDisplayName: setting.GetStr(conf.SiteTitle),
		RPID:          rpID,
		RPOrigins:     rpOrigins,
	})
}

func resolveWebAuthnConfig(apiURL, customRPID, customRPOrigins string) (string, []string, error) {
	rpID := strings.TrimSpace(customRPID)
	rpOrigins := parseWebAuthnOrigins(customRPOrigins)

	if rpID == "" || len(rpOrigins) == 0 {
		siteUrl, err := url.Parse(apiURL)
		if err != nil {
			return "", nil, err
		}
		if rpID == "" {
			rpID = siteUrl.Hostname()
		}
		if len(rpOrigins) == 0 {
			rpOrigins = []string{fmt.Sprintf("%s://%s", siteUrl.Scheme, siteUrl.Host)}
		}
	}

	return rpID, rpOrigins, nil
}

func parseWebAuthnOrigins(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r' || r == ' ' || r == '\t'
	})
	origins := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		origin := normalizeOrigin(part)
		if origin == "" {
			continue
		}
		if _, ok := seen[origin]; ok {
			continue
		}
		seen[origin] = struct{}{}
		origins = append(origins, origin)
	}
	return origins
}

func normalizeOrigin(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if u, err := url.Parse(s); err == nil && u.Scheme != "" && u.Host != "" {
		return fmt.Sprintf("%s://%s", strings.ToLower(u.Scheme), u.Host)
	}
	return strings.TrimRight(s, "/")
}
