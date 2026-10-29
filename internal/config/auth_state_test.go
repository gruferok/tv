package config

import "testing"

func TestAuthStateReturnsCurrentSnapshot(t *testing.T) {
	c := &Config{}
	c.Auth.Disabled = true
	c.Auth.Token = "old"
	if disabled, token := c.AuthState(); !disabled || token != "old" {
		t.Fatalf("AuthState() = (%v, %q), want (true, old)", disabled, token)
	}
	c.Begin()
	c.Auth.Disabled = false
	c.Auth.Token = "new"
	c.End()
	if disabled, token := c.AuthState(); disabled || token != "new" {
		t.Fatalf("AuthState() = (%v, %q), want (false, new)", disabled, token)
	}
}
