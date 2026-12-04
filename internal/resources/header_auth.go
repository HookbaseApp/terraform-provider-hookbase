package resources

import (
	"encoding/base64"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hookbase/terraform-provider-hookbase/internal/client"
)

// Header auth (API migration 0154): a source can check a static credential in a header instead of
// its provider's signature. The credential is the source's signing secret. The API stores the
// verification header lowercase and the credential normalized (normalizeHeaderAuthSecret in
// api/src/ingest/header-auth.ts), so the values read back can differ from the configured ones.
// State keeps the configured value whenever the API stored what it would make of it.

// verificationMethods are the API's VERIFICATION_METHODS: the provider's signature, or a static
// credential (bearer, basic or a named header).
var verificationMethods = []string{"signature", "bearer", "basic", "header"}

// maxVerificationHeaderLength is the API's MAX_VERIFICATION_HEADER_LENGTH.
const maxVerificationHeaderLength = 100

// isHeaderAuthMethod reports whether method checks a static credential (the API's headerAuthMethod).
// signature, an unknown method and "" do not.
func isHeaderAuthMethod(method string) bool {
	return method == "bearer" || method == "basic" || method == "header"
}

// verificationMethodOf is the method a verification_method value stands for: "signature" for null
// (a state that predates the attribute; the API reads a missing method as signature).
func verificationMethodOf(v types.String) string {
	if v.IsNull() || v.ValueString() == "" {
		return "signature"
	}
	return v.ValueString()
}

// verificationMethodToState is verification_method as the API reports it, kept as sent so a
// method added later reads back unchanged. An API that predates header auth omits it, and every
// source it has checks the provider's signature.
func verificationMethodToState(method *string) types.String {
	if method == nil || *method == "" {
		return types.StringValue("signature")
	}
	return types.StringValue(*method)
}

// verificationHeaderToState returns the state value for verification_header: null when the API
// has none, prior when the API stored it (trimmed and lowercased, as resolveVerification does), so
// "X-Webhook-Token" shows no diff against the API's "x-webhook-token", and otherwise the API's
// value, so a header changed outside Terraform shows in the next plan.
func verificationHeaderToState(prior types.String, api *string) types.String {
	if api == nil || *api == "" {
		return types.StringNull()
	}
	if !prior.IsNull() && !prior.IsUnknown() && normalizeVerificationHeader(prior.ValueString()) == *api {
		return prior
	}
	return types.StringValue(*api)
}

// normalizeVerificationHeader is a header name the way the API stores it: trimmed and lowercased.
func normalizeVerificationHeader(name string) string {
	return strings.ToLower(client.TrimLikeJavaScript(name))
}

// normalizeHeaderAuthSecret mirrors the API's normalizeHeaderAuthSecret: the credential the API
// stores for a configured one. The value is trimmed; basic takes "Basic <base64>", bare base64 or a
// plain "username:password" and stores the canonical base64 of the pair; bearer drops a pasted
// "Bearer " prefix; header stores the trimmed token. A method that is not a header-auth one
// returns the value trimmed.
func normalizeHeaderAuthSecret(method, secret string) string {
	trimmed := client.TrimLikeJavaScript(secret)
	switch method {
	case "basic":
		bare := stripAuthScheme(trimmed, "basic")
		if strings.Contains(bare, ":") {
			return base64.StdEncoding.EncodeToString([]byte(bare))
		}
		// btoa(atob(bare)): re-encodes base64 written without its padding or with spaces in it.
		// Not base64 at all: kept as is (the API then refuses it).
		decoded, ok := forgivingBase64Decode(bare)
		if !ok {
			return bare
		}
		return base64.StdEncoding.EncodeToString(decoded)
	case "bearer":
		return stripAuthScheme(trimmed, "bearer")
	}
	return trimmed
}

// stripAuthScheme removes a leading "<scheme><whitespace>" (the scheme in any letter case), as the
// API's /^bearer\s+/i and /^basic\s+/i replacements do. JavaScript's \s is the same set of
// characters its trim removes.
func stripAuthScheme(value, scheme string) string {
	if len(value) <= len(scheme) || !strings.EqualFold(value[:len(scheme)], scheme) {
		return value
	}
	rest := value[len(scheme):]
	stripped := client.TrimLeftLikeJavaScript(rest)
	if stripped == rest {
		// No whitespace after the scheme name: not a prefix (e.g. a token that starts "bearer").
		return value
	}
	return stripped
}

// forgivingBase64Decode is the WHATWG forgiving-base64 decode that JavaScript's atob uses: ASCII
// whitespace is ignored, the "=" padding is optional, and the unused low bits of the last
// character are discarded. ok is false for anything atob would throw on.
func forgivingBase64Decode(s string) ([]byte, bool) {
	data := strings.Map(func(r rune) rune {
		switch r {
		case '\t', '\n', '\f', '\r', ' ':
			return -1
		}
		return r
	}, s)
	if len(data)%4 == 0 {
		data = strings.TrimSuffix(data, "=")
		data = strings.TrimSuffix(data, "=")
	}
	if len(data)%4 == 1 {
		return nil, false
	}
	for _, r := range data {
		isAlnum := (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if !isAlnum && r != '+' && r != '/' {
			return nil, false
		}
	}
	// RawStdEncoding is not strict, so it discards the trailing bits as atob does.
	decoded, err := base64.RawStdEncoding.DecodeString(data)
	if err != nil {
		return nil, false
	}
	return decoded, true
}

// storedSecretMatches reports whether the API, given the configured secret for a source of
// provider checked by method, stores the revealed one. For a header-auth method that is the
// credential after the API's normalization ("Bearer abc" stores "abc", "user:pass" its base64); for
// the provider's signature it is the secret after normalizeProviderSecret. A method added to the
// API later is compared exactly.
func storedSecretMatches(method, provider, configured, revealed string) bool {
	if isHeaderAuthMethod(method) {
		return normalizeHeaderAuthSecret(method, configured) == revealed
	}
	if method != "signature" {
		return configured == revealed
	}
	return normalizeProviderSecret(provider, configured) == revealed
}

// basicAuthProviders are the providers whose signature is an HTTP Basic pair: the API's
// isBasicAuthProvider (a shared_secret scheme with the "Basic " prefix). The API stores their
// "username:password" secret as its base64.
var basicAuthProviders = map[string]bool{"chargebee": true, "pipedrive": true}

// normalizeProviderSecret mirrors the API's create and update: the secret is trimmed, and for a
// basic-auth provider a pasted "Basic " prefix is dropped and a "username:password" pair is stored
// as its base64. Anything else is stored as trimmed. Without this, a pair configured for chargebee
// or pipedrive read back as base64 and showed a diff on every plan.
func normalizeProviderSecret(provider, secret string) string {
	trimmed := client.TrimLikeJavaScript(secret)
	if !basicAuthProviders[provider] {
		return trimmed
	}
	bare := stripAuthScheme(trimmed, "basic")
	if strings.Contains(bare, ":") {
		return base64.StdEncoding.EncodeToString([]byte(bare))
	}
	return bare
}
