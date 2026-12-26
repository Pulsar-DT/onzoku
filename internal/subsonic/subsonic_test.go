package subsonic

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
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
		{"v=1.17.0&c=x&" + valid, ErrServerOutdated},
		{"v=2.0.0&c=x&" + valid, ErrServerOutdated},
		{"v=0.9.0&c=x&" + valid, ErrClientOutdated},
		{"v=1.abc&c=x&" + valid, ErrGeneric},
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

func TestInitOrLoadMasterKeyPersistence(t *testing.T) {
	dir := t.TempDir()

	// First boot: generates and persists master.key.
	if err := InitOrLoadMasterKey("", dir, nil); err != nil {
		t.Fatalf("first boot InitOrLoadMasterKey: %v", err)
	}
	if MasterKeyEphemeral() {
		t.Fatal("expected persistent master key on first boot, got ephemeral")
	}
	firstKey := append([]byte(nil), MasterKey()...)
	if len(firstKey) != 32 {
		t.Fatalf("first key len = %d, want 32", len(firstKey))
	}

	keyPath := filepath.Join(dir, "master.key")
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat master.key: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("master.key perm = %#o, want 0600", perm)
	}
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read master.key: %v", err)
	}
	if trimmed := strings.TrimSpace(string(raw)); len(trimmed) != 64 {
		t.Fatalf("persisted key hex len = %d, want 64", len(trimmed))
	}

	// Encrypt something with first boot key.
	enc, err := EncryptPassword("survives-restart")
	if err != nil {
		t.Fatalf("EncryptPassword: %v", err)
	}

	// Second boot: reloads the exact same key from master.key.
	if err := InitMasterKey(""); err != nil { // clobber active key to simulate fresh boot
		t.Fatalf("reset key: %v", err)
	}
	if err := InitOrLoadMasterKey("", dir, nil); err != nil {
		t.Fatalf("second boot InitOrLoadMasterKey: %v", err)
	}
	if MasterKeyEphemeral() {
		t.Fatal("expected persistent master key on second boot, got ephemeral")
	}
	if !bytes.Equal(firstKey, MasterKey()) {
		t.Fatal("second boot loaded a different master key")
	}
	if dec, err := DecryptPassword(enc); err != nil || dec != "survives-restart" {
		t.Fatalf("DecryptPassword after reload = %q, err=%v", dec, err)
	}

	// Explicit configuredKey always takes precedence over master.key.
	explicit := "0123456789abcdef0123456789abcdef"
	if err := InitOrLoadMasterKey(explicit, dir, nil); err != nil {
		t.Fatalf("explicit InitOrLoadMasterKey: %v", err)
	}
	if MasterKeyEphemeral() {
		t.Fatal("expected non-ephemeral key when explicit key provided")
	}
	if !bytes.Equal([]byte(explicit), MasterKey()) {
		t.Fatal("explicit configuredKey did not take precedence over master.key")
	}

	// Unwritable dataDir (file blocking directory creation) falls back to ephemeral.
	blockingFile := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blockingFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := InitOrLoadMasterKey("", blockingFile, nil); err != nil {
		t.Fatalf("fallback InitOrLoadMasterKey: %v", err)
	}
	if !MasterKeyEphemeral() {
		t.Fatal("expected ephemeral fallback when master.key cannot be persisted")
	}
}

type failOnReadBody struct{}

func (failOnReadBody) Read([]byte) (int, error) {
	return 0, os.ErrInvalid
}

func (failOnReadBody) Close() error { return nil }

func TestParseParamsMultipartUploadNeverReadsBodyPreAuth(t *testing.T) {
	req, err := http.NewRequest(http.MethodPost, "http://localhost/rest/upload.view?f=json", failOnReadBody{})
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "multipart/form-data; boundary=----abc")

	_, subErr := ParseParamsWithOptions(req, false)
	if subErr == nil || subErr.Code != ErrMissingParameter {
		t.Fatalf("expected ErrMissingParameter without reading body, got %+v", subErr)
	}

	// With query apiKey auth, ParseParamsWithOptions succeeds without reading body.
	reqAuth, err := http.NewRequest(http.MethodPost, "http://localhost/rest/upload.view?v=1.16.1&c=test&f=json&apiKey=secretkey", failOnReadBody{})
	if err != nil {
		t.Fatal(err)
	}
	reqAuth.Header.Set("Content-Type", "multipart/form-data; boundary=----abc")

	params, subErr := ParseParamsWithOptions(reqAuth, false)
	if subErr != nil {
		t.Fatalf("unexpected error for query-authed upload: %+v", subErr)
	}
	if params.ApiKey != "secretkey" {
		t.Fatalf("ApiKey = %q, want secretkey", params.ApiKey)
	}
}
