// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package workerauth

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity/authority"
	"k8s.io/apimachinery/pkg/types"
)

type tokenClaims struct {
	subject, namespace, serviceAccount, pod string
	serviceAccountUID, podUID               types.UID
	expiresAt                               time.Time
}

// This only extracts claims from the exact credential later sent to TokenReview.
// It verifies no signature and can never authenticate by itself. Reject duplicate
// keys (including case aliases), ambiguous NumericDates and unbound legacy tokens.
func parseClaims(token string, now time.Time) (tokenClaims, error) {
	bad := tokenClaims{}
	parts := strings.Split(token, ".")
	if len(token) > 16*1024 || len(parts) != 3 || parts[2] == "" || strings.ContainsAny(token, "\r\n\t ") {
		return bad, authority.ErrDenied
	}
	decode := func(s string) (map[string]any, error) {
		raw, err := base64.RawURLEncoding.Strict().DecodeString(s)
		if err != nil || len(raw) == 0 || !utf8.Valid(raw) {
			return nil, authority.ErrDenied
		}
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		v, err := jsonValue(d, 0)
		if err != nil {
			return nil, err
		}
		if _, err = d.Token(); err != io.EOF {
			return nil, authority.ErrDenied
		}
		m, ok := v.(map[string]any)
		if !ok {
			return nil, authority.ErrDenied
		}
		return m, nil
	}
	header, err := decode(parts[0])
	if err != nil {
		return bad, err
	}
	alg, _ := header["alg"].(string)
	switch alg {
	case "RS256", "RS384", "RS512", "ES256", "ES384", "ES512", "PS256", "PS384", "PS512", "EdDSA":
	default:
		return bad, authority.ErrDenied
	}
	if _, err := base64.RawURLEncoding.Strict().DecodeString(parts[2]); err != nil {
		return bad, authority.ErrDenied
	}
	claims, err := decode(parts[1])
	if err != nil {
		return bad, err
	}
	date := func(key string) (int64, bool) {
		n, ok := claims[key].(json.Number)
		if !ok {
			return 0, false
		}
		value, e := n.Int64()
		return value, e == nil && value > 0 && value <= 253402300799
	}
	exp, ok1 := date("exp")
	iat, ok2 := date("iat")
	nbf, ok3 := date("nbf")
	aud, ok := claims["aud"].([]any)
	if !ok1 || !ok2 || !ok3 || exp <= iat || exp <= nbf || iat > now.Unix() || nbf > now.Unix() || now.Unix() >= exp || !ok || len(aud) != 1 || aud[0] != authority.Audience {
		return bad, authority.ErrDenied
	}
	k, ok := claims["kubernetes.io"].(map[string]any)
	if !ok {
		return bad, authority.ErrDenied
	}
	sa, ok1 := k["serviceaccount"].(map[string]any)
	pod, ok2 := k["pod"].(map[string]any)
	if !ok1 || !ok2 {
		return bad, authority.ErrDenied
	}
	str := func(m map[string]any, key string) string { s, _ := m[key].(string); return s }
	c := tokenClaims{subject: str(claims, "sub"), namespace: str(k, "namespace"), serviceAccount: str(sa, "name"), serviceAccountUID: types.UID(str(sa, "uid")), pod: str(pod, "name"), podUID: types.UID(str(pod, "uid")), expiresAt: time.Unix(exp, 0)}
	if c.namespace == "" || c.serviceAccount == "" || c.pod == "" || !validUID(c.serviceAccountUID) || !validUID(c.podUID) || c.subject != "system:serviceaccount:"+c.namespace+":"+c.serviceAccount {
		return bad, authority.ErrDenied
	}
	return c, nil
}

func jsonValue(d *json.Decoder, depth int) (any, error) {
	if depth > 16 {
		return nil, authority.ErrDenied
	}
	t, err := d.Token()
	if err != nil || t == nil {
		return nil, authority.ErrDenied
	}
	switch t {
	case json.Delim('{'):
		m := map[string]any{}
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			s, ok := key.(string)
			folded := strings.ToLower(s)
			if err != nil || !ok || seen[folded] || len(m) >= 128 {
				return nil, authority.ErrDenied
			}
			seen[folded] = true
			value, err := jsonValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			m[s] = value
		}
		end, err := d.Token()
		if err != nil || end != json.Delim('}') {
			return nil, authority.ErrDenied
		}
		return m, nil
	case json.Delim('['):
		v := []any{}
		for d.More() {
			if len(v) >= 128 {
				return nil, authority.ErrDenied
			}
			item, err := jsonValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			v = append(v, item)
		}
		end, err := d.Token()
		if err != nil || end != json.Delim(']') {
			return nil, authority.ErrDenied
		}
		return v, nil
	default:
		if _, ok := t.(json.Delim); ok {
			return nil, authority.ErrDenied
		}
		return t, nil
	}
}
