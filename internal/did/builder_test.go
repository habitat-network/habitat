package did

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
)

func TestBuilder_Atproto(t *testing.T) {
	ident := New(syntax.DID("did:web:alice.example.com")).
		AtprotoKey("zpubkey").
		Build()

	require.Equal(t, syntax.DID("did:web:alice.example.com"), ident.DID)
	require.Equal(t, map[string]identity.VerificationMethod{
		"atproto": {
			Type:               "Multikey",
			PublicKeyMultibase: "zpubkey",
		},
	}, ident.Keys)
}

func TestBuilder_HabitatKey(t *testing.T) {
	ident := New(syntax.DID("did:web:alice.example.com")).
		HabitatKey("zhabitatkey").
		Build()

	require.Equal(t, syntax.DID("did:web:alice.example.com"), ident.DID)
	require.Equal(t, map[string]identity.VerificationMethod{
		"habitat": {
			Type:               "Multikey",
			PublicKeyMultibase: "zhabitatkey",
		},
	}, ident.Keys)
}

func TestBuilder_Services(t *testing.T) {
	ident := New(syntax.DID("did:web:alice.example.com")).
		Atgrp("https://pear.example.com").
		ATProtoPDS("https://pear.example.com").
		Build()

	require.Equal(t, map[string]identity.ServiceEndpoint{
		"atgrp": {
			Type: "AtgrpGroupHost",
			URL:  "https://pear.example.com",
		},
		"atproto_pds": {
			Type: "AtprotoPersonalDataServer",
			URL:  "https://pear.example.com",
		},
	}, ident.Services)
}

func TestBuilder_WebEncodesPort(t *testing.T) {
	// Ports are percent-encoded in the DID but not the URL, per the did:web spec.
	ident := Web("sap.example.com:8443").Build()
	require.Equal(t, syntax.DID("did:web:sap.example.com%3A8443"), ident.DID)
}

func TestBuilder_Custom(t *testing.T) {
	ident := New(syntax.DID("did:web:alice.example.com")).
		AlsoKnownAs("at://alice.example.com").
		VerificationMethod("custom", "CustomType", "zcust").
		Service("custom", "CustomServer", "https://custom.example.com").
		Build()

	require.Equal(t, []string{"at://alice.example.com"}, ident.AlsoKnownAs)
	require.Equal(t, map[string]identity.VerificationMethod{
		"custom": {
			Type:               "CustomType",
			PublicKeyMultibase: "zcust",
		},
	}, ident.Keys)
	require.Equal(t, map[string]identity.ServiceEndpoint{
		"custom": {
			Type: "CustomServer",
			URL:  "https://custom.example.com",
		},
	}, ident.Services)
}

func TestBuilder_Handle(t *testing.T) {
	ident := New(syntax.DID("did:web:alice.example.com")).
		Handle(syntax.Handle("alice.example.com")).
		Build()

	require.Equal(t, syntax.Handle("alice.example.com"), ident.Handle)
	require.Equal(t, []string{"at://alice.example.com"}, ident.AlsoKnownAs)
}

func TestBuilder_Web(t *testing.T) {
	require.Equal(t, syntax.DID("did:web:example.com"), Web("example.com").Build().DID)
	require.Equal(t, syntax.DID("did:web:example.com%3A8443"), Web("example.com:8443").Build().DID)
}
