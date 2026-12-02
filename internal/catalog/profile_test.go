package catalog

import (
	"strings"
	"testing"
)

func TestShopProfileInput(t *testing.T) {
	in := ShopProfileInput{
		Story: "  Kue rumahan sejak 1998.  ", Address: " Jl. Melati 5, Bandung ",
		MapsURL: " https://maps.app.goo.gl/abc123 ", WhatsAppPhone: "0812-3456-789",
	}.normalize()
	if err := in.validate(); err != nil {
		t.Fatalf("validate() = %v", err)
	}
	want := ShopProfileInput{
		Story: "Kue rumahan sejak 1998.", Address: "Jl. Melati 5, Bandung",
		MapsURL: "https://maps.app.goo.gl/abc123", WhatsAppPhone: "+628123456789",
	}
	if in != want {
		t.Errorf("normalize() = %+v, want %+v", in, want)
	}
	if err := (ShopProfileInput{}).normalize().validate(); err != nil {
		t.Errorf("an empty profile: validate() = %v, want it allowed", err)
	}
	// Postgres text cannot hold NUL; a pasted one is dropped, not an error.
	if got := (ShopProfileInput{Story: "Kue\x00 rumahan", Address: "\x00Jl. Melati"}).normalize(); got.Story != "Kue rumahan" || got.Address != "Jl. Melati" {
		t.Errorf("normalize() = %+v, want NUL dropped", got)
	}
	// Limits count characters, as Postgres's char_length does, not bytes.
	if err := (ShopProfileInput{Story: strings.Repeat("é", 1000), Address: strings.Repeat("é", 300)}).validate(); err != nil {
		t.Errorf("a story of 1000 and an address of 300 characters: validate() = %v", err)
	}

	for _, tc := range []struct {
		name  string
		in    ShopProfileInput
		field string
	}{
		{"story of 1001 characters", ShopProfileInput{Story: strings.Repeat("é", 1001)}, "story"},
		{"address of 301 characters", ShopProfileInput{Address: strings.Repeat("é", 301)}, "address"},
		{"map over http", ShopProfileInput{MapsURL: "http://maps.google.com/?q=bandung"}, "maps_url"},
		{"map that runs a script", ShopProfileInput{MapsURL: "javascript:alert(1)"}, "maps_url"},
		{"map passing for another site", ShopProfileInput{MapsURL: "https://maps.google.com@contoh.com/"}, "maps_url"},
		{"map without a host", ShopProfileInput{MapsURL: "https://"}, "maps_url"},
		{"map with only a port", ShopProfileInput{MapsURL: "https://:443/peta"}, "maps_url"},
		{"map in capitals the database would refuse", ShopProfileInput{MapsURL: "HTTPS://maps.google.com"}, "maps_url"},
		{"map of 501 characters", ShopProfileInput{MapsURL: "https://a.id/" + strings.Repeat("a", 488)}, "maps_url"},
		{"phone with letters", ShopProfileInput{WhatsAppPhone: "0812-abc-789"}, "whatsapp_phone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := invalidFields(t, tc.in.normalize().validate())
			if len(got) != 1 || got[tc.field] == "" {
				t.Errorf("fields = %v, want one on %s", got, tc.field)
			}
		})
	}
}

func TestShopProfile_WhatsAppURL(t *testing.T) {
	if got := (ShopProfile{WhatsAppPhone: "+628123456789"}).WhatsAppURL(); got != "https://wa.me/628123456789" {
		t.Errorf("WhatsAppURL() = %q", got)
	}
	if got := (ShopProfile{}).WhatsAppURL(); got != "" {
		t.Errorf("WhatsAppURL() without a number = %q, want empty", got)
	}
}
