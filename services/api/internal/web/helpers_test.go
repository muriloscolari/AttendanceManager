package web

import "testing"

func TestGoogleMapsURL(t *testing.T) {
	got := GoogleMapsURL("Av. Paulista, 1000 - São Paulo, SP")
	want := "https://www.google.com/maps/search/?api=1&query=Av.+Paulista%2C+1000+-+S%C3%A3o+Paulo%2C+SP"
	if got != want {
		t.Fatalf("GoogleMapsURL = %q, want %q", got, want)
	}
	if GoogleMapsURL("   ") != "" {
		t.Fatal("empty location should produce an empty URL")
	}
}
