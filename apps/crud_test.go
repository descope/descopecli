package apps

import (
	"maps"
	"testing"

	"github.com/descope/go-sdk/descope"
)

func TestAttributeScopesToClaimMapping(t *testing.T) {
	mappings := attributeScopesToClaimMapping([]*descope.ThirdPartyApplicationScope{
		{Name: "contact", Description: "Fetch user contact details", Values: []string{"displayName", "email", "customAttributes.team", "customAttributes.", "unknown"}},
		{Name: "empty", Description: "No attributes"},
	})

	if len(mappings) != 2 {
		t.Fatalf("expected 2 mappings, got %d", len(mappings))
	}
	contact := mappings[0]
	if contact.Scope != "contact" || contact.Description != "Fetch user contact details" || !contact.Mandatory || contact.UseProjectMapping {
		t.Errorf("unexpected contact mapping %+v", contact)
	}
	expectedClaims := map[string]string{
		"name":           "{{user.name}}",
		"email":          "{{user.email}}",
		"email_verified": "{{user.verifiedEmail}}",
		"team":           "{{user.customAttributes.team}}",
	}
	if !maps.Equal(expectedClaims, contact.Claims) {
		t.Errorf("unexpected claims %v", contact.Claims)
	}
	if len(mappings[1].Claims) != 0 || mappings[1].Scope != "empty" {
		t.Errorf("unexpected empty mapping %+v", mappings[1])
	}
}
