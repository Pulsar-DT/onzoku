package subsonic

import (
	"net/http"
	"net/url"
	"testing"
)

func reqWith(t *testing.T, query string) *http.Request {
	t.Helper()
	r, err := http.NewRequest(http.MethodGet, "/rest/ping.view?"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

const validCreds = "u=admin&p=password"

func TestParseParamsMissingCredentials(t *testing.T) {
	_, err := ParseParams(reqWith(t, "v=1.16.1&c=lyra-test"))
	if err == nil || err.Code != ErrMissingParameter {
		t.Fatalf("err = %+v, want code %d", err, ErrMissingParameter)
	}
}

func TestParseParamsConflictingAuth(t *testing.T) {
	_, err := ParseParams(reqWith(t, "v=1.16.1&c=x&apiKey=abc&u=admin&p=password"))
	if err == nil || err.Code != ErrConflictingAuth {
		t.Fatalf("err = %+v, want code %d", err, ErrConflictingAuth)
	}
}

func TestParseParamsMissingVersion(t *testing.T) {
	_, err := ParseParams(reqWith(t, "c=x&" + validCreds))
	if err == nil || err.Code != ErrMissingParameter {
		t.Fatalf("err = %+v, want code %d", err, ErrMissingParameter)
	}
}

func TestParseParamsClientOutdated(t *testing.T) {
	// Minor version newer than the server (1.16.1).
	_, err := ParseParams(reqWith(t, "v=1.17.0&c=x&" + validCreds))
	if err == nil || err.Code != ErrClientOutdated {
		t.Fatalf("err = %+v, want code %d", err, ErrClientOutdated)
	}
}

func TestParseParamsMajorMismatch(t *testing.T) {
	_, err := ParseParams(reqWith(t, "v=2.0.0&c=x&" + validCreds))
	if err == nil || err.Code != ErrClientOutdated {
		t.Fatalf("err = %+v, want code %d", err, ErrClientOutdated)
	}
}

func TestParseParamsOlderMinorOK(t *testing.T) {
	p, err := ParseParams(reqWith(t, "v=1.14.0&c=x&" + validCreds))
	if err != nil {
		t.Fatalf("err = %+v, want nil", err)
	}
	if p.Format != "xml" {
		t.Errorf("default format = %q, want xml", p.Format)
	}
}

func TestParseParamsMissingClient(t *testing.T) {
	_, err := ParseParams(reqWith(t, "v=1.16.1&" + validCreds))
	if err == nil || err.Code != ErrMissingParameter {
		t.Fatalf("err = %+v, want code %d", err, ErrMissingParameter)
	}
}

func TestParseParamsBadFormat(t *testing.T) {
	_, err := ParseParams(reqWith(t, "v=1.16.1&c=x&f=yaml&" + validCreds))
	if err == nil || err.Code != ErrGeneric {
		t.Fatalf("err = %+v, want code %d", err, ErrGeneric)
	}
}

func TestParseParamsFormatsAndAuthShapes(t *testing.T) {
	// JSON format, password auth.
	p, err := ParseParams(reqWith(t, "v=1.16.1&c=x&f=json&" + validCreds))
	if err != nil {
		t.Fatal(err)
	}
	if p.Format != "json" || p.Username != "admin" || p.Password != "password" {
		t.Errorf("params = %+v", p)
	}

	// Token + salt auth shape.
	p, err = ParseParams(reqWith(t, "v=1.16.1&c=x&f=jsonp&u=admin&t=tok&s=salt"))
	if err != nil {
		t.Fatal(err)
	}
	if p.Token != "tok" || p.Salt != "salt" || p.Format != "jsonp" {
		t.Errorf("params = %+v", p)
	}

	// API-key-only auth shape.
	p, err = ParseParams(reqWith(t, "v=1.16.1&c=x&apiKey=abc"))
	if err != nil {
		t.Fatal(err)
	}
	if p.ApiKey != "abc" {
		t.Errorf("params = %+v", p)
	}

	// enc: hex password passes through untouched.
	enc := url.Values{}
	enc.Set("v", "1.16.1")
	enc.Set("c", "x")
	enc.Set("u", "admin")
	enc.Set("p", "enc:70617373")
	r, _ := http.NewRequest(http.MethodGet, "/rest/ping.view?"+enc.Encode(), nil)
	p, err = ParseParams(r)
	if err != nil {
		t.Fatal(err)
	}
	if p.Password != "enc:70617373" {
		t.Errorf("Password = %q", p.Password)
	}
}
