package channels

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestWhatsAppVerifySignature(t *testing.T) {
	body := []byte(`{"object":"whatsapp_business_account"}`)
	secret := "meta-app-secret"

	tests := []struct {
		name      string
		appSecret string
		header    string
		want      bool
	}{
		{"no secret configured skips verification", "", "", true},
		{"valid signature", secret, sign(secret, body), true},
		{"missing header", secret, "", false},
		{"missing sha256 prefix", secret, hex.EncodeToString([]byte("x")), false},
		{"invalid hex", secret, "sha256=zzzz", false},
		{"wrong signature", secret, sign("other-secret", body), false},
		{"tampered body", secret, sign(secret, []byte("different")), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wa := &WhatsAppChannel{appSecret: tt.appSecret}
			if got := wa.verifySignature(tt.header, body); got != tt.want {
				t.Errorf("verifySignature() = %v, want %v", got, tt.want)
			}
		})
	}
}
