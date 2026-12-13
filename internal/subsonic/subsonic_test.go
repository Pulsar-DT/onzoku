package subsonic

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	if err := InitMasterKey(""); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func TestMasterKeyAndPasswordCrypto(t *testing.T) {
	for _, n := range []int{16, 24, 32} {
		if err := InitMasterKey(strings.Repeat("a", n)); err != nil {
			t.Fatalf("len %d: %v", n, err)
		}
		if MasterKeyEphemeral() {
			t.Fatalf("len %d: unexpectedly ephemeral", n)
		}
	}
	if err := InitMasterKey(strings.Repeat("a", 20)); err == nil || !strings.Contains(err.Error(), "master key") {
		t.Fatalf("want master key sizing error, got %v", err)
	}
	if err := InitMasterKey(""); err != nil || !MasterKeyEphemeral() {
		t.Fatalf("ephemeral master key failed: %v", err)
	}
	first := append([]byte(nil), masterKey...)
	_ = InitMasterKey("")
	if bytes.Equal(first, masterKey) {
		t.Fatal("two ephemeral keys identical")
	}

	enc, err := EncryptPassword("s3cret!")
	if err != nil {
		t.Fatal(err)
	}
	if dec, err := DecryptPassword(enc); err != nil || dec != "s3cret!" {
		t.Fatalf("round trip = %q, err=%v", dec, err)
	}
	b, _ := EncryptPassword("s3cret!")
	if b == enc {
		t.Error("identical ciphertexts for same plaintext")
	}
	if _, err := DecryptPassword("!!!not-base64!!!"); err == nil {
		t.Error("expected error for non-base64")
	}
}

func TestValidateCredentialsAndAPIKeyHash(t *testing.T) {
	stored, err := EncryptPassword("hunter2")
	if err != nil {
		t.Fatal(err)
	}
	if !ValidateCredentials(stored, &Params{Password: "hunter2"}) || ValidateCredentials(stored, &Params{Password: "wrong"}) {
		t.Error("plaintext credential validation failed")
	}
	if !ValidateCredentials(stored, &Params{Password: "enc:" + hex.EncodeToString([]byte("hunter2"))}) ||
		ValidateCredentials(stored, &Params{Password: "enc:" + hex.EncodeToString([]byte("nope"))}) {
		t.Error("enc: hex validation failed")
	}
	salt := "abc123"
	h := md5.New()
	h.Write([]byte("hunter2"))
	h.Write([]byte(salt))
	tok := hex.EncodeToString(h.Sum(nil))
	if !ValidateCredentials(stored, &Params{Token: tok, Salt: salt}) ||
		ValidateCredentials(stored, &Params{Token: tok, Salt: "bad"}) {
		t.Error("token+salt validation failed")
	}
	if a, b := HashAPIKey("k1"), HashAPIKey("k1"); a != b || len(a) != 64 || a == HashAPIKey("k2") {
		t.Error("HashAPIKey mismatch")
	}
}

func TestParseParams(t *testing.T) {
	reqWith := func(q string) *http.Request {
		r, err := http.NewRequest(http.MethodGet, "/rest/ping.view?"+q, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	const valid = "u=admin&p=password"
	for _, tc := range []struct {
		q    string
		code int
	}{
		{"v=1.16.1&c=onzoku-test", ErrMissingParameter},
		{"v=1.16.1&c=x&apiKey=abc&" + valid, ErrConflictingAuth},
		{"c=x&" + valid, ErrMissingParameter},
		{"v=1.17.0&c=x&" + valid, ErrClientOutdated},
		{"v=2.0.0&c=x&" + valid, ErrClientOutdated},
		{"v=1.16.1&" + valid, ErrMissingParameter},
		{"v=1.16.1&c=x&f=yaml&" + valid, ErrGeneric},
	} {
		_, err := ParseParams(reqWith(tc.q))
		if err == nil || err.Code != tc.code {
			t.Errorf("%q -> err=%+v, want code %d", tc.q, err, tc.code)
		}
	}
	if p, err := ParseParams(reqWith("v=1.14.0&c=x&" + valid)); err != nil || p.Format != "xml" {
		t.Fatalf("older minor = %+v, err=%v", p, err)
	}
	if p, err := ParseParams(reqWith("v=1.16.1&c=x&f=json&" + valid)); err != nil || p.Format != "json" || p.Username != "admin" {
		t.Fatalf("json = %+v, err=%v", p, err)
	}
	if p, err := ParseParams(reqWith("v=1.16.1&c=x&apiKey=abc")); err != nil || p.ApiKey != "abc" {
		t.Fatalf("apiKey = %+v, err=%v", p, err)
	}
	enc := url.Values{"v": {"1.16.1"}, "c": {"x"}, "u": {"admin"}, "p": {"enc:70617373"}}
	if p, err := ParseParams(reqWith(enc.Encode())); err != nil || p.Password != "enc:70617373" {
		t.Fatalf("enc = %+v, err=%v", p, err)
	}
}

func TestServerNameRelease(t *testing.T) {
	if ServerName != "Onzoku" {
		t.Fatalf("ServerName = %q, want %q", ServerName, "Onzoku")
	}
	if resp := NewResponse(nil); resp.Type != "Onzoku" {
		t.Fatalf("NewResponse(nil).Type = %q, want %q", resp.Type, "Onzoku")
	}
}

func TestValidateCredentialsEdgeCases(t *testing.T) {
	stored, err := EncryptPassword("hunter2")
	if err != nil {
		t.Fatal(err)
	}
	if ValidateCredentials("not-valid-ciphertext", &Params{Password: "hunter2"}) {
		t.Error("expected false for invalid stored ciphertext")
	}
	if ValidateCredentials(stored, &Params{Password: ""}) {
		t.Error("expected false for empty password")
	}
	if ValidateCredentials(stored, &Params{Password: "hunter22"}) {
		t.Error("expected false for mismatched password length")
	}
	if ValidateCredentials(stored, &Params{Token: "short", Salt: "abc123"}) {
		t.Error("expected false for short token")
	}
}
