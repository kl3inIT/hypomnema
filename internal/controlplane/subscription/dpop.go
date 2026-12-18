// Ported from 9router-go (https://github.com/luqman-v1/9router-go), MIT License. Copyright (c) 2024-2026 decolua and contributors. Copyright (c) 2026 Luqmanul Hakim.

package subscription

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// DPoP (RFC 9449) proofs for token endpoints that bind OAuth refresh tokens to
// a P-256 (ES256) key pair.
//
// Read on 2026-12-10:
//   - omp (can1357/oh-my-pi, commit 925afcc839): packages/ai/src/registry/oauth/dpop.ts;
//   - opencode (anomalyco/opencode, commit ed4b4676): packages/core/src/oauth/dpop.ts;
//   - pi (badlogic/pi-mono, commit b097416cc): packages/ai/src/auth/oauth/google-ai-ultra.ts.

const (
	dpopCoordinateBytes = 32
	dpopSignatureBytes  = 64
	dpopRandomJTIBytes  = 24
)

// DPoPPublicJWK is the public half of a P-256 DPoP key as carried in the
// dpop+jwt header: exactly kty, crv, x, and y (no ext or key_ops).
type DPoPPublicJWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// DPoPPrivateJWK is the P-256 private JWK stored in vault.KeyDPoPKey.
type DPoPPrivateJWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
	D   string `json:"d"`
}

// DPoPKey is an ECDSA P-256 key ready to sign RFC 9449 ES256 proofs.
type DPoPKey struct {
	priv *ecdsa.PrivateKey
	pub  DPoPPublicJWK
}

// PublicJWK returns the public JWK embedded in each signed proof's header.
func (k *DPoPKey) PublicJWK() DPoPPublicJWK { return k.pub }

// PublicKey returns the underlying ECDSA P-256 public key.
func (k *DPoPKey) PublicKey() *ecdsa.PublicKey { return &k.priv.PublicKey }

// DPoPClaims are the claims of one RFC 9449 §4.2 proof.
type DPoPClaims struct {
	HTM   string
	HTU   string
	JTI   string
	Nonce string
	IAT   int64
}

// GenerateDPoPKey creates a fresh ECDSA P-256 key pair and returns both the
// signing handle and the private JWK to persist in the vault.
func GenerateDPoPKey() (*DPoPKey, DPoPPrivateJWK, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, DPoPPrivateJWK{}, fmt.Errorf("generating DPoP key: %w", err)
	}

	dBytes, err := priv.Bytes()
	if err != nil {
		return nil, DPoPPrivateJWK{}, fmt.Errorf("encoding DPoP private key: %w", err)
	}

	pubBytes, err := priv.PublicKey.Bytes() // uncompressed: 0x04 || x(32) || y(32)
	if err != nil || len(pubBytes) != 1+2*dpopCoordinateBytes {
		return nil, DPoPPrivateJWK{}, fmt.Errorf("encoding DPoP public key: %w", err)
	}

	pub := DPoPPublicJWK{
		Kty: "EC",
		Crv: "P-256",
		X:   base64.RawURLEncoding.EncodeToString(pubBytes[1 : 1+dpopCoordinateBytes]),
		Y:   base64.RawURLEncoding.EncodeToString(pubBytes[1+dpopCoordinateBytes:]),
	}
	privJWK := DPoPPrivateJWK{
		Kty: pub.Kty,
		Crv: pub.Crv,
		X:   pub.X,
		Y:   pub.Y,
		D:   base64.RawURLEncoding.EncodeToString(dBytes),
	}

	return &DPoPKey{priv: priv, pub: pub}, privJWK, nil
}

// MarshalDPoPPrivateJWK encodes a DPoPPrivateJWK as JSON for vault.KeyDPoPKey.
func MarshalDPoPPrivateJWK(jwk DPoPPrivateJWK) (string, error) {
	b, err := json.Marshal(jwk)
	if err != nil {
		return "", fmt.Errorf("marshaling DPoP private JWK: %w", err)
	}

	return string(b), nil
}

// ParseDPoPPrivateJWK decodes and validates a stored P-256 private JWK JSON string.
func ParseDPoPPrivateJWK(raw string) (*DPoPKey, error) {
	var jwk DPoPPrivateJWK
	if err := json.Unmarshal([]byte(raw), &jwk); err != nil {
		return nil, fmt.Errorf("decoding DPoP private JWK: %w", err)
	}

	if jwk.Kty != "EC" || jwk.Crv != "P-256" || jwk.X == "" || jwk.Y == "" || jwk.D == "" {
		return nil, errors.New("invalid DPoP private JWK: expected EC P-256 with x, y, d")
	}

	xBytes, err := base64.RawURLEncoding.DecodeString(jwk.X)
	if err != nil || len(xBytes) != dpopCoordinateBytes {
		return nil, errors.New("invalid DPoP private JWK: bad x coordinate")
	}

	yBytes, err := base64.RawURLEncoding.DecodeString(jwk.Y)
	if err != nil || len(yBytes) != dpopCoordinateBytes {
		return nil, errors.New("invalid DPoP private JWK: bad y coordinate")
	}

	dBytes, err := base64.RawURLEncoding.DecodeString(jwk.D)
	if err != nil || len(dBytes) != dpopCoordinateBytes {
		return nil, errors.New("invalid DPoP private JWK: bad d scalar")
	}

	priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), dBytes)
	if err != nil {
		return nil, fmt.Errorf("invalid DPoP private JWK scalar: %w", err)
	}

	uncompressed, err := priv.PublicKey.Bytes() // 0x04 || x(32) || y(32)
	if err != nil || len(uncompressed) != 1+2*dpopCoordinateBytes ||
		!bytes.Equal(uncompressed[1:1+dpopCoordinateBytes], xBytes) ||
		!bytes.Equal(uncompressed[1+dpopCoordinateBytes:], yBytes) {
		return nil, errors.New("invalid DPoP private JWK: public point does not match private key")
	}

	return &DPoPKey{
		priv: priv,
		pub: DPoPPublicJWK{
			Kty: jwk.Kty,
			Crv: jwk.Crv,
			X:   jwk.X,
			Y:   jwk.Y,
		},
	}, nil
}

type dpopHeader struct {
	Typ string        `json:"typ"`
	Alg string        `json:"alg"`
	JWK DPoPPublicJWK `json:"jwk"`
}

type dpopPayload struct {
	JTI   string `json:"jti"`
	HTM   string `json:"htm"`
	HTU   string `json:"htu"`
	IAT   int64  `json:"iat"`
	Nonce string `json:"nonce,omitempty"`
}

// SignDPoPProof signs a compact RFC 9449 dpop+jwt proof using ES256 with a raw
// 64-byte IEEE P1363 r||s signature (never ASN.1 DER).
func SignDPoPProof(key *DPoPKey, claims DPoPClaims) (string, error) {
	if key == nil || key.priv == nil {
		return "", errors.New("signing DPoP proof: nil key")
	}

	headerBytes, err := json.Marshal(dpopHeader{
		Typ: "dpop+jwt",
		Alg: "ES256",
		JWK: key.pub,
	})
	if err != nil {
		return "", fmt.Errorf("encoding DPoP header: %w", err)
	}

	payloadBytes, err := json.Marshal(dpopPayload{
		JTI:   claims.JTI,
		HTM:   claims.HTM,
		HTU:   claims.HTU,
		IAT:   claims.IAT,
		Nonce: claims.Nonce,
	})
	if err != nil {
		return "", fmt.Errorf("encoding DPoP payload: %w", err)
	}

	signingInput := base64.RawURLEncoding.EncodeToString(headerBytes) + "." +
		base64.RawURLEncoding.EncodeToString(payloadBytes)

	digest := sha256.Sum256([]byte(signingInput))

	r, s, err := ecdsa.Sign(rand.Reader, key.priv, digest[:])
	if err != nil {
		return "", fmt.Errorf("signing DPoP proof: %w", err)
	}

	var sig [dpopSignatureBytes]byte
	r.FillBytes(sig[:dpopCoordinateBytes])
	s.FillBytes(sig[dpopCoordinateBytes:])

	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig[:]), nil
}

// VerifyProof checks a proof's ES256 R||S signature against the key's public half.
func (k *DPoPKey) VerifyProof(proof string) error {
	if k == nil || k.priv == nil {
		return errors.New("verifying DPoP proof: nil key")
	}

	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		return fmt.Errorf("dpop proof has %d segments, want 3", len(parts))
	}

	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != dpopSignatureBytes {
		return errors.New("dpop proof signature is not a 64-byte R||S value")
	}

	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(sig[:dpopCoordinateBytes])
	s := new(big.Int).SetBytes(sig[dpopCoordinateBytes:])

	if !ecdsa.Verify(&k.priv.PublicKey, digest[:], r, s) {
		return errors.New("dpop proof signature does not verify")
	}

	return nil
}

// DPoPCodeJTI returns the deterministic jti for a Google AI Ultra authorization
// code exchange: base64url(SHA-256(code)).
func DPoPCodeJTI(code string) string {
	sum := sha256.Sum256([]byte(code))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// RandomDPoPJTI returns a fresh random 24-byte base64url jti for token refreshes.
func RandomDPoPJTI() string {
	return base64.RawURLEncoding.EncodeToString(randomBytes(dpopRandomJTIBytes))
}
