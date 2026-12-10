package auth

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/ed448"
)

func mintJWT(t *testing.T, secret string, claims map[string]any) string {
	t.Helper()
	return mintHMACJWT(t, "HS256", []byte(secret), claims)
}

func mintHMACJWT(t *testing.T, alg string, secret []byte, claims map[string]any) string {
	t.Helper()
	unsigned := mintUnsignedJWT(t, alg, "", claims)
	hash := sha256.New
	if alg == "HS384" {
		hash = sha512.New384
	}
	if alg == "HS512" {
		hash = sha512.New
	}
	mac := hmac.New(hash, secret)
	mac.Write([]byte(unsigned))
	return signedJWT(unsigned, mac.Sum(nil))
}

func mintUnsignedJWT(t *testing.T, alg, kid string, claims map[string]any) string {
	t.Helper()
	headerValue := map[string]string{"alg": alg, "typ": "JWT"}
	if kid != "" {
		headerValue["kid"] = kid
	}
	headerBytes, err := json.Marshal(headerValue)
	if err != nil {
		t.Fatal(err)
	}
	header := base64.RawURLEncoding.EncodeToString(headerBytes)
	body, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	payload := base64.RawURLEncoding.EncodeToString(body)
	return header + "." + payload
}

func signedJWT(unsigned string, signature []byte) string {
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func marshalJWKS(t *testing.T, keys ...map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"keys": keys})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func assertJWTValidAndTamperRejected(t *testing.T, token, rawJWKS string, now time.Time) {
	t.Helper()
	claims, err := VerifyJWT(token, VerifyOptions{JWKS: rawJWKS}, now)
	if err != nil {
		t.Fatal(err)
	}
	if claims["role"] != "authenticated" {
		t.Fatalf("claims = %#v", claims)
	}
	parts := strings.Split(token, ".")
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	signature[len(signature)-1] ^= 1
	if _, err := VerifyJWT(signedJWT(parts[0]+"."+parts[1], signature), VerifyOptions{JWKS: rawJWKS}, now); err == nil {
		t.Fatal("tampered signature should fail")
	}
}

func TestVerifyHS256AndProjectSecretDerivation(t *testing.T) {
	now := time.Unix(1000, 0)
	secret := DeriveSharedJWTSecret("master", "demo")
	token := mintJWT(t, secret, map[string]any{
		"role": "authenticated",
		"exp":  now.Add(time.Hour).Unix(),
	})
	claims, err := VerifyHS256(token, secret, now)
	if err != nil {
		t.Fatal(err)
	}
	if claims["role"] != "authenticated" {
		t.Fatalf("role = %v", claims["role"])
	}
	if _, err := VerifyHS256(token, DeriveSharedJWTSecret("master", "other"), now); err == nil {
		t.Fatal("token signed for one project must not verify for another project")
	}
}

func TestVerifyHS256RejectsExpiredAndWrongAlgorithm(t *testing.T) {
	now := time.Unix(1000, 0)
	secret := "secret"
	expired := mintJWT(t, secret, map[string]any{"exp": now.Add(-time.Second).Unix()})
	if _, err := VerifyHS256(expired, secret, now); err == nil {
		t.Fatal("expired token should fail")
	}
	noneHeader := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	body := base64.RawURLEncoding.EncodeToString([]byte(`{"role":"anon"}`))
	if _, err := VerifyHS256(noneHeader+"."+body+".sig", secret, now); err == nil {
		t.Fatal("non-HS256 token should fail")
	}
}

func TestVerifyJWTRejectsInvalidRegisteredClaimTypes(t *testing.T) {
	now := time.Unix(1000, 0)
	tests := []struct {
		name   string
		claims map[string]any
		want   string
	}{
		{name: "exp", claims: map[string]any{"exp": "invalid"}, want: "The JWT 'exp' claim must be a number"},
		{name: "nbf", claims: map[string]any{"nbf": "invalid"}, want: "The JWT 'nbf' claim must be a number"},
		{name: "iat", claims: map[string]any{"iat": "invalid"}, want: "The JWT 'iat' claim must be a number"},
		{name: "aud object", claims: map[string]any{"aud": map[string]any{"invalid": "value"}}, want: "The JWT 'aud' claim must be a string or an array of strings"},
		{name: "aud array item", claims: map[string]any{"aud": []any{map[string]any{"invalid": "value"}, "test"}}, want: "The JWT 'aud' claim must be a string or an array of strings"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			token := mintJWT(t, "secret", tc.claims)
			_, err := VerifyJWT(token, VerifyOptions{Secret: "secret"}, now)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("VerifyJWT error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestExtractTokenStrictRejectsEmptyBearer(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer ")
	token, err := ExtractTokenStrict(req)
	if err != ErrEmptyJWT {
		t.Fatalf("ExtractTokenStrict error = %v", err)
	}
	if token != "" {
		t.Fatalf("token = %q", token)
	}

	req.Header.Set("Authorization", "bearer token")
	token, err = ExtractTokenStrict(req)
	if err != nil {
		t.Fatal(err)
	}
	if token != "token" {
		t.Fatalf("token = %q", token)
	}

	req.Header.Set("Authorization", "Basic ignored")
	req.Header.Set("apikey", "api-token")
	token, err = ExtractTokenStrict(req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(token, "api-token") {
		t.Fatalf("token = %q", token)
	}
}

func TestVerifyJWTSupportsAudienceRolePathAndHS512(t *testing.T) {
	now := time.Unix(1000, 0)
	token := mintHMACJWT(t, "HS512", []byte("secret"), map[string]any{
		"aud": "authenticated-users",
		"app_metadata": map[string]any{
			"role": "service_role",
		},
		"exp": now.Add(time.Hour).Unix(),
	})
	claims, err := VerifyJWT(token, VerifyOptions{Secret: "secret", Audiences: []string{"authenticated-users"}}, now)
	if err != nil {
		t.Fatal(err)
	}
	role, err := RoleFromClaims(claims, "anon", map[string]bool{"anon": true, "service_role": true}, "app_metadata.role")
	if err != nil {
		t.Fatal(err)
	}
	if role != "service_role" {
		t.Fatalf("role = %q", role)
	}
	if _, err := VerifyJWT(token, VerifyOptions{Secret: "secret", Audiences: []string{"other"}}, now); err == nil {
		t.Fatal("wrong audience should fail")
	}
}

func TestVerifyJWTAudienceMatchesPostgRESTEmptySemantics(t *testing.T) {
	now := time.Unix(1000, 0)
	tests := []struct {
		name    string
		claims  map[string]any
		wantErr string
	}{
		{name: "missing audience", claims: map[string]any{"exp": now.Add(time.Hour).Unix()}},
		{name: "null audience", claims: map[string]any{"aud": nil, "exp": now.Add(time.Hour).Unix()}},
		{name: "empty array audience", claims: map[string]any{"aud": []any{}, "exp": now.Add(time.Hour).Unix()}},
		{name: "matching string audience", claims: map[string]any{"aud": "youraudience", "exp": now.Add(time.Hour).Unix()}},
		{name: "matching array audience", claims: map[string]any{"aud": []any{"other", "youraudience"}, "exp": now.Add(time.Hour).Unix()}},
		{name: "empty string audience", claims: map[string]any{"aud": "", "exp": now.Add(time.Hour).Unix()}, wantErr: "JWT not in audience"},
		{name: "mismatched string audience", claims: map[string]any{"aud": "notyouraudience", "exp": now.Add(time.Hour).Unix()}, wantErr: "JWT not in audience"},
		{name: "mismatched array audience", claims: map[string]any{"aud": []any{"notyouraudience"}, "exp": now.Add(time.Hour).Unix()}, wantErr: "JWT not in audience"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			token := mintJWT(t, "secret", tc.claims)
			_, err := VerifyJWT(token, VerifyOptions{Secret: "secret", Audiences: []string{"youraudience"}}, now)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("VerifyJWT error = %v", err)
				}
				return
			}
			if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("VerifyJWT error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestRoleFromClaimsSupportsPostgRESTJSPathSubset(t *testing.T) {
	claims := map[string]any{
		"app_metadata": map[string]any{
			"roles": []any{"anon", "billing_admin", "service_role"},
			"nested": map[string]any{
				"role": "authenticated",
			},
			"sliced_role":  "prefix_authenticated_suffix",
			"unicode_role": "前service_role后",
		},
	}
	allowed := map[string]bool{
		"anon":          true,
		"authenticated": true,
		"billing_admin": true,
		"service_role":  true,
	}
	tests := []struct {
		name string
		path string
		want string
	}{
		{name: "quoted nested path", path: `."app_metadata"."nested"."role"`, want: "authenticated"},
		{name: "array index", path: `.app_metadata.roles[2]`, want: "service_role"},
		{name: "array exact filter", path: `.app_metadata.roles[?(@ == "service_role")]`, want: "service_role"},
		{name: "array prefix filter", path: `.app_metadata.roles[?(@ ^== "billing")]`, want: "billing_admin"},
		{name: "array suffix filter", path: `.app_metadata.roles[?(@ ==^ "_admin")]`, want: "billing_admin"},
		{name: "array contains filter", path: `.app_metadata.roles[?(@ *== "service")]`, want: "service_role"},
		{name: "string slice", path: `.app_metadata.sliced_role[7:20]`, want: "authenticated"},
		{name: "negative string slice", path: `.app_metadata.sliced_role[-20:-7]`, want: "authenticated"},
		{name: "unicode string slice", path: `.app_metadata.unicode_role[1:13]`, want: "service_role"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			role, err := RoleFromClaims(claims, "anon", allowed, tc.path)
			if err != nil {
				t.Fatal(err)
			}
			if role != tc.want {
				t.Fatalf("role = %q want %q", role, tc.want)
			}
		})
	}
}

func TestVerifyJWTRS256JWKS(t *testing.T) {
	now := time.Unix(1000, 0)
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT","kid":"rsa1"}`))
	body, err := json.Marshal(map[string]any{"role": "authenticated", "exp": now.Add(time.Hour).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	payload := base64.RawURLEncoding.EncodeToString(body)
	unsigned := header + "." + payload
	sum := sha256.Sum256([]byte(unsigned))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	token := unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
	jwks := map[string]any{
		"keys": []map[string]any{{
			"kty": "RSA",
			"kid": "rsa1",
			"alg": "RS256",
			"n":   base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}},
	}
	rawJWKS, err := json.Marshal(jwks)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := VerifyJWT(token, VerifyOptions{JWKS: string(rawJWKS)}, now)
	if err != nil {
		t.Fatal(err)
	}
	if claims["role"] != "authenticated" {
		t.Fatalf("claims = %#v", claims)
	}
}

func TestVerifyJWTOfficialSingleJWK(t *testing.T) {
	token := "eyJhbGciOiJSUzI1NiJ9.eyJyb2xlIjogInBvc3RncmVzdF90ZXN0X2F1dGhvciJ9Cg.CBOYWDvqgAR0YYnZnyDGTQi6AJLc2Pds6_eV3YuBG6I36mj_h05eLhkEKNEDA5ZteMzCiY83P60rC_xtxVd7B6vo3BeF5uoanPS3rrbuHzKPwzsrgrD_CqvEuJ4n7Q9epkQiLsNkcexneENZDRqFjbwZx3DrXiCWwlK3Ytr5NAIGxmy0od-0xNpb2U1nXQyO_Q3mumWFViRt4tmFn_3goDHNKG3Ha_AzImfUNvHnWL78kAc4rbn15vLtWXD8PwtSnZaB4lY4V6RfsaW937srQsmRetvytM1i_bHBnjkjQLAqGbXPyItjtlXPs0uGNBadE8-wgkLtfmSCC4v2DjUthw"
	jwk := `{"alg":"RS256","e":"AQAB","key_ops":["verify"],"kty":"RSA","n":"0etQ2Tg187jb04MWfpuogYGV75IFrQQBxQaGH75eq_FpbkyoLcEpRUEWSbECP2eeFya2yZ9vIO5ScD-lPmovePk4Aa4SzZ8jdjhmAbNykleRPCxMg0481kz6PQhnHRUv3nF5WP479CnObJKqTVdEagVL66oxnX9VhZG9IZA7k0Th5PfKQwrKGyUeTGczpOjaPqbxlunP73j9AfnAt4XCS8epa-n3WGz1j-wfpr_ys57Aq-zBCfqP67UYzNpeI1AoXsJhD9xSDOzvJgFRvc3vm2wjAW4LEMwi48rCplamOpZToIHEPIaPzpveYQwDnB1HFTR1ove9bpKJsHmi-e2uzQ","use":"sig"}`
	claims, err := VerifyJWT(token, VerifyOptions{JWKS: jwk}, time.Unix(1000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if claims["role"] != "postgrest_test_author" {
		t.Fatalf("claims = %#v", claims)
	}
}

func TestVerifyJWTECDSAJWKS(t *testing.T) {
	now := time.Unix(1000, 0)
	claims := map[string]any{"role": "authenticated", "exp": now.Add(time.Hour).Unix()}
	tests := []struct {
		alg            string
		curve          elliptic.Curve
		curveName      string
		hash           crypto.Hash
		coordinateSize int
	}{
		{alg: "ES256", curve: elliptic.P256(), curveName: "P-256", hash: crypto.SHA256, coordinateSize: 32},
		{alg: "ES384", curve: elliptic.P384(), curveName: "P-384", hash: crypto.SHA384, coordinateSize: 48},
		{alg: "ES512", curve: elliptic.P521(), curveName: "P-521", hash: crypto.SHA512, coordinateSize: 66},
	}
	for _, tc := range tests {
		t.Run(tc.alg, func(t *testing.T) {
			key, err := ecdsa.GenerateKey(tc.curve, rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			unsigned := mintUnsignedJWT(t, tc.alg, "ec1", claims)
			hasher := tc.hash.New()
			hasher.Write([]byte(unsigned))
			r, s, err := ecdsa.Sign(rand.Reader, key, hasher.Sum(nil))
			if err != nil {
				t.Fatal(err)
			}
			signature := make([]byte, 2*tc.coordinateSize)
			r.FillBytes(signature[:tc.coordinateSize])
			s.FillBytes(signature[tc.coordinateSize:])
			rawJWKS := marshalJWKS(t, map[string]any{
				"kty": "EC",
				"kid": "ec1",
				"alg": tc.alg,
				"crv": tc.curveName,
				"x":   base64.RawURLEncoding.EncodeToString(key.X.FillBytes(make([]byte, tc.coordinateSize))),
				"y":   base64.RawURLEncoding.EncodeToString(key.Y.FillBytes(make([]byte, tc.coordinateSize))),
			})
			assertJWTValidAndTamperRejected(t, signedJWT(unsigned, signature), rawJWKS, now)
		})
	}
}

func TestVerifyJWTEd25519JWKS(t *testing.T) {
	now := time.Unix(1000, 0)
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	unsigned := mintUnsignedJWT(t, "EdDSA", "ed1", map[string]any{
		"role": "authenticated",
		"exp":  now.Add(time.Hour).Unix(),
	})
	signature := ed25519.Sign(privateKey, []byte(unsigned))
	rawJWKS := marshalJWKS(t, map[string]any{
		"kty": "OKP",
		"kid": "ed1",
		"alg": "EdDSA",
		"crv": "Ed25519",
		"x":   base64.RawURLEncoding.EncodeToString(publicKey),
	})
	assertJWTValidAndTamperRejected(t, signedJWT(unsigned, signature), rawJWKS, now)
}

func TestVerifyJWTEd448JWKS(t *testing.T) {
	now := time.Unix(1000, 0)
	publicKey, privateKey, err := ed448.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	unsigned := mintUnsignedJWT(t, "EdDSA", "ed448-1", map[string]any{
		"role": "authenticated",
		"exp":  now.Add(time.Hour).Unix(),
	})
	signature := ed448.Sign(privateKey, []byte(unsigned), "")
	rawJWKS := marshalJWKS(t, map[string]any{
		"kty": "OKP",
		"kid": "ed448-1",
		"alg": "EdDSA",
		"crv": "Ed448",
		"x":   base64.RawURLEncoding.EncodeToString(publicKey),
	})
	assertJWTValidAndTamperRejected(t, signedJWT(unsigned, signature), rawJWKS, now)
}

func TestVerifyEd448RFC8032Vector(t *testing.T) {
	publicKey, err := hex.DecodeString("5fd7449b59b461fd2ce787ec616ad46a1da1342485a70e1f8a0ea75d80e96778edf124769b46c7061bd6783df1e50f6cd1fa1abeafe8256180")
	if err != nil {
		t.Fatal(err)
	}
	signature, err := hex.DecodeString("533a37f6bbe457251f023c0d88f976ae2dfb504a843e34d2074fd823d41a591f2b233f034f628281f2fd7a22ddd47d7828c59bd0a21bfd3980ff0d2028d4b18a9df63e006c5d1c2d345b925d8dc00b4104852db99ac5c7cdda8530a113a0f4dbb61149f05a7363268c71d95808ff2e652600")
	if err != nil {
		t.Fatal(err)
	}
	key := jwk{Kty: "OKP", Alg: "EdDSA", Crv: "Ed448", X: base64.RawURLEncoding.EncodeToString(publicKey)}
	if err := verifyEdDSA(nil, signature, "EdDSA", key); err != nil {
		t.Fatalf("RFC 8032 Ed448 vector failed: %v", err)
	}
}

func TestVerifyJWTRSAPSSJWKS(t *testing.T) {
	now := time.Unix(1000, 0)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	claims := map[string]any{"role": "authenticated", "exp": now.Add(time.Hour).Unix()}
	tests := []struct {
		alg  string
		hash crypto.Hash
	}{
		{alg: "PS256", hash: crypto.SHA256},
		{alg: "PS384", hash: crypto.SHA384},
		{alg: "PS512", hash: crypto.SHA512},
	}
	for _, tc := range tests {
		t.Run(tc.alg, func(t *testing.T) {
			unsigned := mintUnsignedJWT(t, tc.alg, "rsa-pss1", claims)
			hasher := tc.hash.New()
			hasher.Write([]byte(unsigned))
			signature, err := rsa.SignPSS(rand.Reader, key, tc.hash, hasher.Sum(nil), &rsa.PSSOptions{
				SaltLength: rsa.PSSSaltLengthEqualsHash,
				Hash:       tc.hash,
			})
			if err != nil {
				t.Fatal(err)
			}
			rawJWKS := marshalJWKS(t, map[string]any{
				"kty": "RSA",
				"kid": "rsa-pss1",
				"alg": tc.alg,
				"n":   base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
			})
			assertJWTValidAndTamperRejected(t, signedJWT(unsigned, signature), rawJWKS, now)
		})
	}
}

func TestVerifyJWTRejectsAsymmetricAlgorithmParameterMismatches(t *testing.T) {
	now := time.Unix(1000, 0)
	claims := map[string]any{"role": "authenticated", "exp": now.Add(time.Hour).Unix()}

	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	unsignedEC := mintUnsignedJWT(t, "ES256", "ec1", claims)
	digestEC := sha256.Sum256([]byte(unsignedEC))
	r, s, err := ecdsa.Sign(rand.Reader, ecKey, digestEC[:])
	if err != nil {
		t.Fatal(err)
	}
	signatureEC := make([]byte, 64)
	r.FillBytes(signatureEC[:32])
	s.FillBytes(signatureEC[32:])
	wrongCurveJWKS := marshalJWKS(t, map[string]any{
		"kty": "EC", "kid": "ec1", "alg": "ES256", "crv": "P-384",
		"x": base64.RawURLEncoding.EncodeToString(ecKey.X.FillBytes(make([]byte, 32))),
		"y": base64.RawURLEncoding.EncodeToString(ecKey.Y.FillBytes(make([]byte, 32))),
	})
	if _, err := VerifyJWT(signedJWT(unsignedEC, signatureEC), VerifyOptions{JWKS: wrongCurveJWKS}, now); err == nil {
		t.Fatal("ECDSA key with mismatched curve should fail")
	}

	edPublicKey, edPrivateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	unsignedEd := mintUnsignedJWT(t, "EdDSA", "ed1", claims)
	wrongEdCurveJWKS := marshalJWKS(t, map[string]any{
		"kty": "OKP", "kid": "ed1", "alg": "EdDSA", "crv": "X25519",
		"x": base64.RawURLEncoding.EncodeToString(edPublicKey),
	})
	if _, err := VerifyJWT(signedJWT(unsignedEd, ed25519.Sign(edPrivateKey, []byte(unsignedEd))), VerifyOptions{JWKS: wrongEdCurveJWKS}, now); err == nil {
		t.Fatal("EdDSA key with non-signing curve should fail")
	}

	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	unsignedPSS := mintUnsignedJWT(t, "PS256", "ps1", claims)
	digestPSS := sha256.Sum256([]byte(unsignedPSS))
	nonJOSESignature, err := rsa.SignPSS(rand.Reader, rsaKey, crypto.SHA256, digestPSS[:], &rsa.PSSOptions{SaltLength: 8})
	if err != nil {
		t.Fatal(err)
	}
	pssJWKS := marshalJWKS(t, map[string]any{
		"kty": "RSA", "kid": "ps1", "alg": "PS256",
		"n": base64.RawURLEncoding.EncodeToString(rsaKey.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(rsaKey.E)).Bytes()),
	})
	if _, err := VerifyJWT(signedJWT(unsignedPSS, nonJOSESignature), VerifyOptions{JWKS: pssJWKS}, now); err == nil {
		t.Fatal("RSA-PSS signature with non-JOSE salt length should fail")
	}
}
