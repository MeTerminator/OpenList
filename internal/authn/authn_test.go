package authn

import (
	"reflect"
	"testing"

	"github.com/go-webauthn/webauthn/webauthn"
)

func TestResolveWebAuthnConfig(t *testing.T) {
	tests := []struct {
		name            string
		apiURL          string
		customRPID      string
		customRPOrigins string
		wantRPID        string
		wantOrigins     []string
		wantErr         bool
	}{
		{
			name:        "default from api url",
			apiURL:      "https://files.d.mett.top:444",
			wantRPID:    "files.d.mett.top",
			wantOrigins: []string{"https://files.d.mett.top:444"},
		},
		{
			name:            "custom rp id and comma-separated origins",
			apiURL:          "https://files.d.mett.top:444",
			customRPID:      " mett.top ",
			customRPOrigins: "https://files.mett.top/, https://files.d.mett.top:444/path",
			wantRPID:        "mett.top",
			wantOrigins:     []string{"https://files.mett.top", "https://files.d.mett.top:444"},
		},
		{
			name:            "custom newline-separated origins with duplicates",
			apiURL:          "https://files.d.mett.top:444",
			customRPID:      "files.mett.top",
			customRPOrigins: "https://files.mett.top\nhttps://files.mett.top/\n",
			wantRPID:        "files.mett.top",
			wantOrigins:     []string{"https://files.mett.top"},
		},
		{
			name:        "only custom rp id falls back to api origin",
			apiURL:      "https://files.d.mett.top:444",
			customRPID:  "mett.top",
			wantRPID:    "mett.top",
			wantOrigins: []string{"https://files.d.mett.top:444"},
		},
		{
			name:            "only custom origins falls back to api hostname",
			apiURL:          "https://files.d.mett.top:444",
			customRPOrigins: "https://files.mett.top",
			wantRPID:        "files.d.mett.top",
			wantOrigins:     []string{"https://files.mett.top"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotRPID, gotOrigins, err := resolveWebAuthnConfig(tt.apiURL, tt.customRPID, tt.customRPOrigins)
			if (err != nil) != tt.wantErr {
				t.Fatalf("resolveWebAuthnConfig() error = %v, wantErr %v", err, tt.wantErr)
			}
			if gotRPID != tt.wantRPID {
				t.Errorf("gotRPID = %q, want %q", gotRPID, tt.wantRPID)
			}
			if !reflect.DeepEqual(gotOrigins, tt.wantOrigins) {
				t.Errorf("gotOrigins = %v, want %v", gotOrigins, tt.wantOrigins)
			}
			if _, err := webauthn.New(&webauthn.Config{
				RPDisplayName: "OpenList",
				RPID:          gotRPID,
				RPOrigins:     gotOrigins,
			}); err != nil {
				t.Errorf("webauthn.New() failed: %v", err)
			}
		})
	}
}
