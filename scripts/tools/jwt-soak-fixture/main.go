package main

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	_ "crypto/sha256"
	_ "crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"time"

	"github.com/cloudflare/circl/sign/ed448"
)

type fixture struct {
	JWKS     json.RawMessage   `json:"jwks"`
	Tokens   map[string]string `json:"tokens"`
	Tampered map[string]string `json:"tampered_tokens"`
}

func main() {
	keys := make([]map[string]any, 0, 6)
	tokens := make(map[string]string)

	claims := map[string]any{
		"role": "authenticated",
		"sub":  "shared-rest-soak",
		"iat":  time.Now().Add(-time.Minute).Unix(),
		"exp":  time.Now().Add(24 * time.Hour).Unix(),
	}

	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	must(err)
	keys = append(keys, map[string]any{
		"kty": "RSA",
		"kid": "soak-rsa",
		"use": "sig",
		"n":   encode(rsaKey.N.Bytes()),
		"e":   encode(big.NewInt(int64(rsaKey.E)).Bytes()),
	})
	for _, item := range []struct {
		alg  string
		hash crypto.Hash
		pss  bool
	}{
		{alg: "RS256", hash: crypto.SHA256},
		{alg: "PS256", hash: crypto.SHA256, pss: true},
		{alg: "PS384", hash: crypto.SHA384, pss: true},
		{alg: "PS512", hash: crypto.SHA512, pss: true},
	} {
		unsigned := unsignedJWT(item.alg, "soak-rsa", claims)
		hasher := item.hash.New()
		_, _ = hasher.Write([]byte(unsigned))
		var signature []byte
		if item.pss {
			signature, err = rsa.SignPSS(rand.Reader, rsaKey, item.hash, hasher.Sum(nil), &rsa.PSSOptions{
				SaltLength: rsa.PSSSaltLengthEqualsHash,
				Hash:       item.hash,
			})
		} else {
			signature, err = rsa.SignPKCS1v15(rand.Reader, rsaKey, item.hash, hasher.Sum(nil))
		}
		must(err)
		tokens[item.alg] = signedJWT(unsigned, signature)
	}

	for _, item := range []struct {
		alg            string
		curve          elliptic.Curve
		curveName      string
		hash           crypto.Hash
		coordinateSize int
	}{
		{alg: "ES256", curve: elliptic.P256(), curveName: "P-256", hash: crypto.SHA256, coordinateSize: 32},
		{alg: "ES384", curve: elliptic.P384(), curveName: "P-384", hash: crypto.SHA384, coordinateSize: 48},
		{alg: "ES512", curve: elliptic.P521(), curveName: "P-521", hash: crypto.SHA512, coordinateSize: 66},
	} {
		key, generateErr := ecdsa.GenerateKey(item.curve, rand.Reader)
		must(generateErr)
		kid := "soak-" + item.alg
		keys = append(keys, map[string]any{
			"kty": "EC",
			"kid": kid,
			"use": "sig",
			"alg": item.alg,
			"crv": item.curveName,
			"x":   encode(key.X.FillBytes(make([]byte, item.coordinateSize))),
			"y":   encode(key.Y.FillBytes(make([]byte, item.coordinateSize))),
		})
		unsigned := unsignedJWT(item.alg, kid, claims)
		hasher := item.hash.New()
		_, _ = hasher.Write([]byte(unsigned))
		r, s, signErr := ecdsa.Sign(rand.Reader, key, hasher.Sum(nil))
		must(signErr)
		signature := make([]byte, 2*item.coordinateSize)
		r.FillBytes(signature[:item.coordinateSize])
		s.FillBytes(signature[item.coordinateSize:])
		tokens[item.alg] = signedJWT(unsigned, signature)
	}

	ed25519Public, ed25519Private, err := ed25519.GenerateKey(rand.Reader)
	must(err)
	keys = append(keys, map[string]any{
		"kty": "OKP", "kid": "soak-ed25519", "use": "sig", "alg": "EdDSA",
		"crv": "Ed25519", "x": encode(ed25519Public),
	})
	unsignedEd25519 := unsignedJWT("EdDSA", "soak-ed25519", claims)
	tokens["Ed25519"] = signedJWT(unsignedEd25519, ed25519.Sign(ed25519Private, []byte(unsignedEd25519)))

	ed448Public, ed448Private, err := ed448.GenerateKey(rand.Reader)
	must(err)
	keys = append(keys, map[string]any{
		"kty": "OKP", "kid": "soak-ed448", "use": "sig", "alg": "EdDSA",
		"crv": "Ed448", "x": encode(ed448Public),
	})
	unsignedEd448 := unsignedJWT("EdDSA", "soak-ed448", claims)
	tokens["Ed448"] = signedJWT(unsignedEd448, ed448.Sign(ed448Private, []byte(unsignedEd448), ""))

	rawJWKS, err := json.Marshal(map[string]any{"keys": keys})
	must(err)
	tampered := make(map[string]string, len(tokens))
	for name, token := range tokens {
		tampered[name] = tamperSignature(token)
	}

	encoder := json.NewEncoder(os.Stdout)
	encoder.SetEscapeHTML(false)
	must(encoder.Encode(fixture{JWKS: rawJWKS, Tokens: tokens, Tampered: tampered}))
}

func unsignedJWT(alg, kid string, claims map[string]any) string {
	header, err := json.Marshal(map[string]string{"alg": alg, "kid": kid, "typ": "JWT"})
	must(err)
	payload, err := json.Marshal(claims)
	must(err)
	return encode(header) + "." + encode(payload)
}

func signedJWT(unsigned string, signature []byte) string {
	return unsigned + "." + encode(signature)
}

func tamperSignature(token string) string {
	lastDot := -1
	for i := len(token) - 1; i >= 0; i-- {
		if token[i] == '.' {
			lastDot = i
			break
		}
	}
	if lastDot < 0 {
		panic("invalid generated token")
	}
	signature, err := base64.RawURLEncoding.DecodeString(token[lastDot+1:])
	must(err)
	signature[len(signature)-1] ^= 1
	return token[:lastDot+1] + encode(signature)
}

func encode(value []byte) string {
	return base64.RawURLEncoding.EncodeToString(value)
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
