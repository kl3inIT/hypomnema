package subscription_test

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
)

func verifyDPoPProof(
	t *testing.T, proof string, expectedPub *ecdsa.PublicKey,
) (header map[string]any, payload map[string]any) {
	t.Helper()

	parts := strings.Split(proof, ".")
	require.Len(t, parts, 3, "DPoP proof must be compact JWS with 3 parts")

	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(headerBytes, &header))

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(payloadBytes, &payload))

	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	require.NoError(t, err)
	require.Len(t, sigBytes, 64, "ES256 DPoP signature must be raw 64-byte IEEE P1363 r||s")

	r := new(big.Int).SetBytes(sigBytes[:32])
	s := new(big.Int).SetBytes(sigBytes[32:])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	require.True(t, ecdsa.Verify(expectedPub, digest[:], r, s), "ECDSA P-256 signature must verify")

	return header, payload
}

func TestDPoPKeyGenerationRoundTripAndSignature(t *testing.T) {
	t.Parallel()

	key, privJWK, err := subscription.GenerateDPoPKey()
	require.NoError(t, err)
	assert.Equal(t, "EC", privJWK.Kty)
	assert.Equal(t, "P-256", privJWK.Crv)
	assert.NotEmpty(t, privJWK.X)
	assert.NotEmpty(t, privJWK.Y)
	assert.NotEmpty(t, privJWK.D)

	encoded, err := subscription.MarshalDPoPPrivateJWK(privJWK)
	require.NoError(t, err)

	parsed, err := subscription.ParseDPoPPrivateJWK(encoded)
	require.NoError(t, err)
	assert.Equal(t, key.PublicJWK(), parsed.PublicJWK())

	proof, err := subscription.SignDPoPProof(parsed, subscription.DPoPClaims{
		HTM:   "POST",
		HTU:   "https://oauth2.googleapis.com/token",
		JTI:   "test-jti-1",
		Nonce: "nonce-abc",
		IAT:   1_765_000_000,
	})
	require.NoError(t, err)

	header, payload := verifyDPoPProof(t, proof, key.PublicKey())
	assert.Equal(t, "dpop+jwt", header["typ"])
	assert.Equal(t, "ES256", header["alg"])

	jwkMap, ok := header["jwk"].(map[string]any)
	require.True(t, ok, "header.jwk must be an object")
	assert.Len(t, jwkMap, 4, "public JWK must contain only kty, crv, x, y")
	assert.Equal(t, "EC", jwkMap["kty"])
	assert.Equal(t, "P-256", jwkMap["crv"])
	assert.Equal(t, privJWK.X, jwkMap["x"])
	assert.Equal(t, privJWK.Y, jwkMap["y"])
	assert.NotContains(t, jwkMap, "d")
	assert.NotContains(t, jwkMap, "ext")
	assert.NotContains(t, jwkMap, "key_ops")

	assert.Equal(t, "test-jti-1", payload["jti"])
	assert.Equal(t, "POST", payload["htm"])
	assert.Equal(t, "https://oauth2.googleapis.com/token", payload["htu"])
	assert.Equal(t, "nonce-abc", payload["nonce"])
	assert.InDelta(t, float64(1_765_000_000), payload["iat"], 0)

	// Without nonce, the nonce claim must be omitted.
	proofNoNonce, err := subscription.SignDPoPProof(parsed, subscription.DPoPClaims{
		HTM: "POST",
		HTU: "https://oauth2.googleapis.com/token",
		JTI: "test-jti-2",
		IAT: 1_765_000_001,
	})
	require.NoError(t, err)

	_, payloadNoNonce := verifyDPoPProof(t, proofNoNonce, key.PublicKey())
	assert.NotContains(t, payloadNoNonce, "nonce")
}

func TestDPoPCodeJTIAndRandomJTI(t *testing.T) {
	t.Parallel()

	code := "4/0AeanS0-example-auth-code"
	sum := sha256.Sum256([]byte(code))
	want := base64.RawURLEncoding.EncodeToString(sum[:])

	assert.Equal(t, want, subscription.DPoPCodeJTI(code))
	assert.Equal(t, want, subscription.DPoPCodeJTI(code))

	jti1 := subscription.RandomDPoPJTI()
	jti2 := subscription.RandomDPoPJTI()
	raw1, err := base64.RawURLEncoding.DecodeString(jti1)
	require.NoError(t, err)
	assert.Len(t, raw1, 24)
	assert.NotEqual(t, jti1, jti2)
}

func TestParseDPoPPrivateJWKRejectsInvalidInputs(t *testing.T) {
	t.Parallel()

	_, validJWK, err := subscription.GenerateDPoPKey()
	require.NoError(t, err)

	_, otherJWK, err := subscription.GenerateDPoPKey()
	require.NoError(t, err)

	mismatched := validJWK
	mismatched.X = otherJWK.X
	mismatchedJSON, err := subscription.MarshalDPoPPrivateJWK(mismatched)
	require.NoError(t, err)

	cases := map[string]string{
		"not json":         `{bad`,
		"wrong curve":      `{"kty":"EC","crv":"P-384","x":"a","y":"b","d":"c"}`,
		"missing d":        `{"kty":"EC","crv":"P-256","x":"a","y":"b"}`,
		"mismatched point": mismatchedJSON,
	}

	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := subscription.ParseDPoPPrivateJWK(raw)
			require.Error(t, err)
		})
	}
}
