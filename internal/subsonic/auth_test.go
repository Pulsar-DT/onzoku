package subsonic

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	if err := InitMasterKey(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func TestInitMasterKeySizing(t *testing.T) {
	for _, n := range []int{16, 24, 32} {
		t.Setenv("LYRA_MASTER_KEY", strings.Repeat("a", n))
		if err := InitMasterKey(); err != nil {
			t.Fatalf("len %d: %v", n, err)
		}
		if MasterKeyEphemeral() {
			t.Fatalf("len %d: unexpectedly ephemeral", n)
		}
	}
	t.Setenv("LYRA_MASTER_KEY", strings.Repeat("a", 20))
	err := InitMasterKey()
	if err == nil || !strings.Contains(err.Error(), "LYRA_MASTER_KEY") {
		t.Fatalf("want sizing error naming LYRA_MASTER_KEY, got %v", err)
	}
}

func TestInitMasterKeyEphemeral(t *testing.T) {
	t.Setenv("LYRA_MASTER_KEY", "")
	if err := InitMasterKey(); err != nil {
		t.Fatal(err)
	}
	if !MasterKeyEphemeral() {
		t.Fatal("unset key should be ephemeral")
	}
	first := append([]byte(nil), masterKey...)
	if err := InitMasterKey(); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, masterKey) {
		t.Fatal("two ephemeral keys identical")
	}
}

func TestPasswordRoundTrip(t *testing.T) {
	enc, err := EncryptPassword("s3cret!")
	if err != nil {
		t.Fatal(err)
	}
	dec, err := DecryptPassword(enc)
	if err != nil {
		t.Fatal(err)
	}
	if dec != "s3cret!" {
		t.Errorf("round trip = %q, want %q", dec, "s3cret!")
	}
}

func TestEncryptRandomNonce(t *testing.T) {
	a, err := EncryptPassword("same")
	if err != nil {
		t.Fatal(err)
	}
	b, err := EncryptPassword("same")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Error("identical ciphertexts for same plaintext — nonce not random?")
	}
}

func TestDecryptGarbage(t *testing.T) {
	if _, err := DecryptPassword("!!!not-base64!!!"); err == nil {
		t.Error("expected error for non-base64 input")
	}
}

func TestValidateCredentialsPlaintext(t *testing.T) {
	stored, err := EncryptPassword("hunter2")
	if err != nil {
		t.Fatal(err)
	}
	if !ValidateCredentials(stored, &Params{Password: "hunter2"}) {
		t.Error("correct password rejected")
	}
	if ValidateCredentials(stored, &Params{Password: "wrong"}) {
		t.Error("wrong password accepted")
	}
}

func TestValidateCredentialsEncodedHex(t *testing.T) {
	stored, err := EncryptPassword("hunter2")
	if err != nil {
		t.Fatal(err)
	}
	enc := "enc:" + hex.EncodeToString([]byte("hunter2"))
	if !ValidateCredentials(stored, &Params{Password: enc}) {
		t.Error("enc: hex password rejected")
	}
	bad := "enc:" + hex.EncodeToString([]byte("nope"))
	if ValidateCredentials(stored, &Params{Password: bad}) {
		t.Error("enc: hex wrong password accepted")
	}
}

func TestValidateCredentialsTokenSalt(t *testing.T) {
	stored, err := EncryptPassword("hunter2")
	if err != nil {
		t.Fatal(err)
	}
	salt := "abc123"
	h := md5.New()
	h.Write([]byte("hunter2"))
	h.Write([]byte(salt))
	token := hex.EncodeToString(h.Sum(nil))

	if !ValidateCredentials(stored, &Params{Token: token, Salt: salt}) {
		t.Error("valid token+salt rejected")
	}
	if ValidateCredentials(stored, &Params{Token: token, Salt: "different"}) {
		t.Error("wrong salt accepted")
	}
	if ValidateCredentials(stored, &Params{Token: strings.Repeat("0", 32), Salt: salt}) {
		t.Error("wrong token accepted")
	}
}

func TestHashAPIKeyStable(t *testing.T) {
	a := HashAPIKey("my-api-key")
	b := HashAPIKey("my-api-key")
	if a != b {
		t.Error("hash not deterministic")
	}
	if len(a) != 64 {
		t.Errorf("hash length = %d, want 64 (sha256 hex)", len(a))
	}
	if a == HashAPIKey("other-key") {
		t.Error("different keys, same hash")
	}
}
