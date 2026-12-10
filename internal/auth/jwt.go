package auth

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cloudflare/circl/sign/ed448"
)

var ErrEmptyJWT = errors.New("Empty JWT is sent in Authorization header")

type Result struct {
	Role   string
	Claims map[string]any
}

type VerifyOptions struct {
	Secret    string
	JWKS      string
	Audiences []string
}

func ExtractToken(r *http.Request) string {
	token, _ := ExtractTokenStrict(r)
	return token
}

func ExtractTokenStrict(r *http.Request) (string, error) {
	if h := strings.TrimLeft(r.Header.Get("Authorization"), " \t"); len(h) >= 6 && strings.EqualFold(h[:6], "bearer") {
		if len(h) == 6 {
			return "", ErrEmptyJWT
		}
		next := h[6]
		if next == ' ' || next == '\t' {
			token := strings.TrimSpace(h[7:])
			if token == "" {
				return "", ErrEmptyJWT
			}
			return token, nil
		}
	}
	return strings.TrimSpace(r.Header.Get("apikey")), nil
}

func VerifyHS256(token, secret string, now time.Time) (map[string]any, error) {
	return VerifyJWT(token, VerifyOptions{Secret: secret}, now)
}

func VerifyJWT(token string, opts VerifyOptions, now time.Time) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("Expected 3 parts in JWT; got %d", len(parts))
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("invalid jwt header")
	}
	var header struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return nil, errors.New("invalid jwt header")
	}
	actual, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, errors.New("invalid jwt signature")
	}
	signingInput := []byte(parts[0] + "." + parts[1])
	if opts.JWKS != "" {
		if err := verifyJWKS(signingInput, actual, header.Alg, header.Kid, opts.JWKS); err != nil {
			return nil, err
		}
	} else {
		if err := verifyHMAC(signingInput, actual, header.Alg, []byte(opts.Secret)); err != nil {
			return nil, err
		}
	}

	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("invalid jwt payload")
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, errors.New("invalid jwt claims")
	}
	if err := validateRegisteredClaims(claims); err != nil {
		return nil, err
	}
	if exp, ok := numericClaim(claims["exp"]); ok && exp <= now.Unix() {
		return nil, errors.New("jwt expired")
	}
	if nbf, ok := numericClaim(claims["nbf"]); ok && nbf > now.Unix() {
		return nil, errors.New("jwt not active")
	}
	if len(opts.Audiences) > 0 && !audienceAllowed(claims["aud"], opts.Audiences) {
		return nil, errors.New("JWT not in audience")
	}
	return claims, nil
}

func validateRegisteredClaims(claims map[string]any) error {
	for _, key := range []string{"exp", "nbf", "iat"} {
		raw, ok := claims[key]
		if !ok {
			continue
		}
		if _, valid := numericClaim(raw); !valid {
			return fmt.Errorf("The JWT '%s' claim must be a number", key)
		}
	}
	if raw, ok := claims["aud"]; ok {
		if !validAudienceClaim(raw) {
			return errors.New("The JWT 'aud' claim must be a string or an array of strings")
		}
	}
	return nil
}

func validAudienceClaim(raw any) bool {
	switch v := raw.(type) {
	case nil:
		return true
	case string:
		return true
	case []string:
		return true
	case []any:
		for _, item := range v {
			if _, ok := item.(string); !ok {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func DeriveSharedJWTSecret(master, ref string) string {
	mac := hmac.New(sha256.New, []byte(master))
	mac.Write([]byte("supabase-shared-project-jwt:" + ref))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func RoleFromClaims(claims map[string]any, defaultRole string, allowed map[string]bool, roleClaimKey ...string) (string, error) {
	key := "role"
	if len(roleClaimKey) > 0 && strings.TrimSpace(roleClaimKey[0]) != "" {
		key = strings.TrimSpace(roleClaimKey[0])
	}
	role := roleFromClaimValue(claimAtPath(claims, key), allowed)
	if role == "" {
		role = defaultRole
	}
	if !allowed[role] {
		return "", fmt.Errorf("unsupported role %q", role)
	}
	return role, nil
}

func ValidateRoleClaimKey(path string) error {
	steps, err := parseRoleClaimPath(path)
	if err != nil {
		return err
	}
	if len(steps) == 0 {
		return errors.New("empty role claim path")
	}
	return nil
}

func roleFromClaimValue(raw any, allowed map[string]bool) string {
	switch v := raw.(type) {
	case string:
		return v
	case []string:
		for _, role := range v {
			if allowed[role] {
				return role
			}
		}
	case []any:
		for _, item := range v {
			role, ok := item.(string)
			if ok && allowed[role] {
				return role
			}
		}
	}
	return ""
}

func numericClaim(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		return int64(x), true
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	case int64:
		return x, true
	case int:
		return int64(x), true
	default:
		return 0, false
	}
}

func verifyHMAC(signingInput, signature []byte, alg string, secret []byte) error {
	hash, ok := hmacHash(alg)
	if !ok {
		return fmt.Errorf("unsupported jwt alg %q", alg)
	}
	mac := hmac.New(hash, secret)
	mac.Write(signingInput)
	if !hmac.Equal(mac.Sum(nil), signature) {
		return errors.New("invalid jwt signature")
	}
	return nil
}

func hmacHash(alg string) (func() hash.Hash, bool) {
	switch alg {
	case "HS256":
		return sha256.New, true
	case "HS384":
		return sha512.New384, true
	case "HS512":
		return sha512.New, true
	default:
		return nil, false
	}
}

type jwks struct {
	Keys []jwk `json:"keys"`
}

type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	Crv string `json:"crv"`
	K   string `json:"k"`
	N   string `json:"n"`
	E   string `json:"e"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

func verifyJWKS(signingInput, signature []byte, alg, kid, raw string) error {
	var set jwks
	if err := json.Unmarshal([]byte(raw), &set); err != nil {
		return verifyJWKSWithSingleFallback(signingInput, signature, alg, kid, raw)
	}
	if len(set.Keys) == 0 {
		return verifyJWKSWithSingleFallback(signingInput, signature, alg, kid, raw)
	}
	return verifyJWKSet(signingInput, signature, alg, kid, set)
}

func verifyJWKSWithSingleFallback(signingInput, signature []byte, alg, kid, raw string) error {
	var single jwk
	if singleErr := json.Unmarshal([]byte(raw), &single); singleErr != nil || single.Kty == "" {
		return errors.New("invalid jwt jwks")
	}
	return verifyJWKSet(signingInput, signature, alg, kid, jwks{Keys: []jwk{single}})
}

func verifyJWKSet(signingInput, signature []byte, alg, kid string, set jwks) error {
	if len(set.Keys) == 0 {
		return errors.New("invalid jwt jwks")
	}
	var lastErr error = errors.New("invalid jwt signature")
	for _, key := range set.Keys {
		if kid != "" && key.Kid != "" && kid != key.Kid {
			continue
		}
		if key.Alg != "" && key.Alg != alg {
			continue
		}
		var err error
		switch key.Kty {
		case "oct":
			secret, decErr := base64.RawURLEncoding.DecodeString(key.K)
			if decErr != nil {
				err = decErr
			} else {
				err = verifyHMAC(signingInput, signature, alg, secret)
			}
		case "RSA":
			err = verifyRSA(signingInput, signature, alg, key)
		case "EC":
			err = verifyECDSA(signingInput, signature, alg, key)
		case "OKP":
			err = verifyEdDSA(signingInput, signature, alg, key)
		default:
			err = fmt.Errorf("unsupported jwt jwk kty %q", key.Kty)
		}
		if err == nil {
			return nil
		}
		lastErr = err
	}
	if strings.HasPrefix(lastErr.Error(), "unsupported jwt") {
		return lastErr
	}
	return errors.New("invalid jwt signature")
}

func verifyRSA(signingInput, signature []byte, alg string, key jwk) error {
	hash, ok := rsaHash(alg)
	if !ok {
		return fmt.Errorf("unsupported jwt alg %q", alg)
	}
	nBytes, err := base64.RawURLEncoding.DecodeString(key.N)
	if err != nil {
		return errors.New("invalid jwt jwk modulus")
	}
	eBytes, err := base64.RawURLEncoding.DecodeString(key.E)
	if err != nil {
		return errors.New("invalid jwt jwk exponent")
	}
	n := new(big.Int).SetBytes(nBytes)
	e := int(new(big.Int).SetBytes(eBytes).Int64())
	if n.Sign() == 0 || e <= 0 {
		return errors.New("invalid jwt jwk")
	}
	hasher := hash.New()
	hasher.Write(signingInput)
	publicKey := &rsa.PublicKey{N: n, E: e}
	if strings.HasPrefix(alg, "PS") {
		return rsa.VerifyPSS(publicKey, hash, hasher.Sum(nil), signature, &rsa.PSSOptions{
			SaltLength: rsa.PSSSaltLengthEqualsHash,
			Hash:       hash,
		})
	}
	return rsa.VerifyPKCS1v15(publicKey, hash, hasher.Sum(nil), signature)
}

func rsaHash(alg string) (crypto.Hash, bool) {
	switch alg {
	case "RS256", "PS256":
		return crypto.SHA256, true
	case "RS384", "PS384":
		return crypto.SHA384, true
	case "RS512", "PS512":
		return crypto.SHA512, true
	default:
		return 0, false
	}
}

func verifyECDSA(signingInput, signature []byte, alg string, key jwk) error {
	curve, curveName, hash, coordinateSize, ok := ecdsaParameters(alg)
	if !ok {
		return fmt.Errorf("unsupported jwt alg %q", alg)
	}
	if key.Crv != curveName {
		return errors.New("invalid jwt jwk curve")
	}
	xBytes, err := base64.RawURLEncoding.DecodeString(key.X)
	if err != nil || len(xBytes) != coordinateSize {
		return errors.New("invalid jwt jwk x coordinate")
	}
	yBytes, err := base64.RawURLEncoding.DecodeString(key.Y)
	if err != nil || len(yBytes) != coordinateSize {
		return errors.New("invalid jwt jwk y coordinate")
	}
	x := new(big.Int).SetBytes(xBytes)
	y := new(big.Int).SetBytes(yBytes)
	if !curve.IsOnCurve(x, y) {
		return errors.New("invalid jwt jwk point")
	}
	if len(signature) != 2*coordinateSize {
		return errors.New("invalid jwt signature")
	}
	hasher := hash.New()
	hasher.Write(signingInput)
	r := new(big.Int).SetBytes(signature[:coordinateSize])
	s := new(big.Int).SetBytes(signature[coordinateSize:])
	if !ecdsa.Verify(&ecdsa.PublicKey{Curve: curve, X: x, Y: y}, hasher.Sum(nil), r, s) {
		return errors.New("invalid jwt signature")
	}
	return nil
}

func ecdsaParameters(alg string) (elliptic.Curve, string, crypto.Hash, int, bool) {
	switch alg {
	case "ES256":
		return elliptic.P256(), "P-256", crypto.SHA256, 32, true
	case "ES384":
		return elliptic.P384(), "P-384", crypto.SHA384, 48, true
	case "ES512":
		return elliptic.P521(), "P-521", crypto.SHA512, 66, true
	default:
		return nil, "", 0, 0, false
	}
}

func verifyEdDSA(signingInput, signature []byte, alg string, key jwk) error {
	if alg != "EdDSA" {
		return fmt.Errorf("unsupported jwt alg %q", alg)
	}
	publicKey, err := base64.RawURLEncoding.DecodeString(key.X)
	if err != nil {
		return errors.New("invalid jwt jwk public key")
	}
	switch key.Crv {
	case "Ed25519":
		if len(publicKey) != ed25519.PublicKeySize {
			return errors.New("invalid jwt jwk public key")
		}
		if len(signature) != ed25519.SignatureSize || !ed25519.Verify(ed25519.PublicKey(publicKey), signingInput, signature) {
			return errors.New("invalid jwt signature")
		}
	case "Ed448":
		if len(publicKey) != ed448.PublicKeySize {
			return errors.New("invalid jwt jwk public key")
		}
		if len(signature) != ed448.SignatureSize || !ed448.Verify(ed448.PublicKey(publicKey), signingInput, signature, "") {
			return errors.New("invalid jwt signature")
		}
	default:
		return errors.New("invalid jwt jwk curve")
	}
	return nil
}

func audienceAllowed(raw any, allowed []string) bool {
	want := map[string]bool{}
	for _, aud := range allowed {
		aud = strings.TrimSpace(aud)
		if aud != "" {
			want[aud] = true
		}
	}
	if len(want) == 0 {
		return true
	}
	switch aud := raw.(type) {
	case nil:
		return true
	case string:
		return want[aud]
	case []string:
		if len(aud) == 0 {
			return true
		}
		for _, item := range aud {
			if want[item] {
				return true
			}
		}
	case []any:
		if len(aud) == 0 {
			return true
		}
		for _, item := range aud {
			if s, ok := item.(string); ok && want[s] {
				return true
			}
		}
	}
	return false
}

func claimAtPath(claims map[string]any, path string) any {
	steps, err := parseRoleClaimPath(path)
	if err != nil || len(steps) == 0 {
		return nil
	}
	var current any = claims
	for _, step := range steps {
		switch step.Kind {
		case roleClaimStepKey:
			obj, ok := current.(map[string]any)
			if !ok {
				return nil
			}
			current = obj[step.Name]
		case roleClaimStepIndex:
			values, ok := current.([]any)
			if !ok || step.Index < 0 || step.Index >= len(values) {
				return nil
			}
			current = values[step.Index]
		case roleClaimStepSlice:
			value, ok := current.(string)
			if !ok {
				return nil
			}
			current = sliceRoleClaimString(value, step.SliceStart, step.SliceEnd)
		case roleClaimStepFilter:
			current = applyRoleFilter(current, step.Filter)
		default:
			return nil
		}
	}
	return current
}

type roleClaimStepKind int

const (
	roleClaimStepKey roleClaimStepKind = iota
	roleClaimStepIndex
	roleClaimStepSlice
	roleClaimStepFilter
)

type roleClaimStep struct {
	Kind       roleClaimStepKind
	Name       string
	Index      int
	SliceStart *int
	SliceEnd   *int
	Filter     roleClaimFilter
}

type roleClaimFilter struct {
	Op    string
	Value string
}

func parseRoleClaimPath(path string) ([]roleClaimStep, error) {
	path = strings.TrimSpace(path)
	path = strings.TrimPrefix(path, "$")
	if path == "" {
		return nil, nil
	}
	var steps []roleClaimStep
	for i := 0; i < len(path); {
		if path[i] == '.' {
			i++
			if i >= len(path) {
				return nil, errors.New("empty role claim path segment")
			}
		}
		if path[i] == '[' {
			step, next, err := parseRoleClaimBracket(path, i)
			if err != nil {
				return nil, err
			}
			steps = append(steps, step)
			i = next
			continue
		}
		name, next, err := parsePathName(path, i)
		if err != nil {
			return nil, err
		}
		if name == "" {
			return nil, errors.New("empty role claim path segment")
		}
		steps = append(steps, roleClaimStep{Kind: roleClaimStepKey, Name: name})
		i = next
	}
	return steps, nil
}

func parsePathName(path string, start int) (string, int, error) {
	if start >= len(path) {
		return "", start, nil
	}
	if path[start] == '"' {
		var b strings.Builder
		for i := start + 1; i < len(path); i++ {
			switch path[i] {
			case '\\':
				if i+1 >= len(path) {
					return "", i, errors.New("bad role claim escape")
				}
				b.WriteByte(path[i+1])
				i++
			case '"':
				return b.String(), i + 1, nil
			default:
				b.WriteByte(path[i])
			}
		}
		return "", len(path), errors.New("unterminated role claim string")
	}
	end := start
	for end < len(path) && path[end] != '.' && path[end] != '[' {
		end++
	}
	return strings.TrimSpace(path[start:end]), end, nil
}

func parseRoleClaimBracket(path string, start int) (roleClaimStep, int, error) {
	end := strings.IndexByte(path[start:], ']')
	if end < 0 {
		return roleClaimStep{}, start, errors.New("unterminated role claim bracket")
	}
	raw := strings.TrimSpace(path[start+1 : start+end])
	next := start + end + 1
	if strings.HasPrefix(raw, "?(") {
		filter, ok := parseRoleClaimFilter(raw)
		if !ok {
			return roleClaimStep{}, start, errors.New("bad role claim filter")
		}
		return roleClaimStep{Kind: roleClaimStepFilter, Filter: filter}, next, nil
	}
	if strings.Contains(raw, ":") {
		startIdx, endIdx, ok := parseRoleClaimSlice(raw)
		if !ok {
			return roleClaimStep{}, start, errors.New("bad role claim slice")
		}
		return roleClaimStep{Kind: roleClaimStepSlice, SliceStart: startIdx, SliceEnd: endIdx}, next, nil
	}
	idx, err := strconv.Atoi(raw)
	if err != nil || idx < 0 {
		return roleClaimStep{}, start, errors.New("bad role claim index")
	}
	return roleClaimStep{Kind: roleClaimStepIndex, Index: idx}, next, nil
}

func parseRoleClaimSlice(raw string) (*int, *int, bool) {
	before, after, ok := strings.Cut(raw, ":")
	if !ok {
		return nil, nil, false
	}
	start, ok := parseOptionalRoleClaimInt(before)
	if !ok {
		return nil, nil, false
	}
	end, ok := parseOptionalRoleClaimInt(after)
	if !ok {
		return nil, nil, false
	}
	return start, end, true
}

func parseOptionalRoleClaimInt(raw string) (*int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, true
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return nil, false
	}
	return &value, true
}

func parseRoleClaimFilter(raw string) (roleClaimFilter, bool) {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "?(") && strings.HasSuffix(raw, ")") {
		raw = strings.TrimSpace(raw[2 : len(raw)-1])
	}
	raw = strings.TrimSpace(strings.TrimPrefix(raw, "@"))
	for _, op := range []string{"==^", "==", "!=", "^==", "*=="} {
		if before, after, ok := strings.Cut(raw, op); ok && strings.TrimSpace(before) == "" {
			value := strings.TrimSpace(after)
			value = strings.Trim(value, `"`)
			return roleClaimFilter{Op: op, Value: value}, true
		}
	}
	return roleClaimFilter{}, false
}

func applyRoleFilter(raw any, filter roleClaimFilter) any {
	values, ok := raw.([]any)
	if !ok {
		return nil
	}
	for _, value := range values {
		s, ok := value.(string)
		if ok && roleFilterMatch(s, filter) {
			return s
		}
	}
	return nil
}

func roleFilterMatch(value string, filter roleClaimFilter) bool {
	switch filter.Op {
	case "==":
		return value == filter.Value
	case "!=":
		return value != filter.Value
	case "==^":
		return strings.HasSuffix(value, filter.Value)
	case "^==":
		return strings.HasPrefix(value, filter.Value)
	case "*==":
		return strings.Contains(value, filter.Value)
	default:
		return false
	}
}

func sliceRoleClaimString(value string, start, end *int) string {
	runes := []rune(value)
	length := len(runes)
	s := 0
	if start != nil {
		s = normalizeRoleClaimSliceIndex(*start, length)
	}
	e := length
	if end != nil {
		e = normalizeRoleClaimSliceIndex(*end, length)
	}
	if s >= e {
		return ""
	}
	return string(runes[s:e])
}

func normalizeRoleClaimSliceIndex(value, length int) int {
	if value < 0 {
		value = length + value
	}
	if value < 0 {
		return 0
	}
	if value > length {
		return length
	}
	return value
}
