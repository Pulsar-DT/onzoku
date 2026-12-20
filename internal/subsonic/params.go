package subsonic

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/pulsar-dt/onzoku/internal/types"
)

type Params struct {
	Username string
	Password string
	Token    string
	Salt     string
	ApiKey   string
	Version  string
	Client   string
	Format   string
}

func isMultipartUpload(r *http.Request) bool {
	if r.URL.Path != "/rest/upload" && r.URL.Path != "/rest/upload.view" {
		return false
	}
	return strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data")
}

func ParseParams(r *http.Request) (*Params, *types.Error) {
	return ParseParamsWithOptions(r, false)
}

// ParseParamsWithOptions parses Subsonic authentication and request parameters.
// When allowNoAuth is true, requests without explicit Subsonic credentials
// (no u/p/t/s/apiKey) are allowed through with empty auth fields so callers
// (e.g. trusted-proxy SSO middleware) can resolve the user from proxy headers.
func ParseParamsWithOptions(r *http.Request, allowNoAuth bool) (*Params, *types.Error) {
	q := r.URL.Query()
	queryHasAuth := q.Has("apiKey") || (q.Has("u") && (q.Has("p") || (q.Has("t") && q.Has("s"))))

	if !isMultipartUpload(r) || !queryHasAuth {
		if err := r.ParseMultipartForm(4 << 20); err != nil && !errors.Is(err, http.ErrNotMultipart) {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				e := NewError(ErrGeneric)
				e.Message = "Request body too large"
				return nil, e
			}
			return nil, NewError(ErrGeneric)
		}
		if err := r.ParseForm(); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				e := NewError(ErrGeneric)
				e.Message = "Request body too large"
				return nil, e
			}
			return nil, NewError(ErrGeneric)
		}
		q = r.Form
		if r.MultipartForm != nil {
			for k, vs := range r.MultipartForm.Value {
				if _, ok := q[k]; !ok {
					q[k] = vs
				}
			}
		}
	}

	if q.Has("apiKey") && q.Has("u") {
		return nil, NewError(ErrConflictingAuth)
	}

	hasApiKey := q.Has("apiKey")
	hasPassword := q.Has("u") && (q.Has("p") || (q.Has("t") && q.Has("s")))
	hasPartialUserAuth := q.Has("u") && !hasPassword

	if hasApiKey && hasPassword {
		return nil, NewError(ErrConflictingAuth)
	}

	noExplicitAuth := !hasApiKey && !hasPassword
	if noExplicitAuth && (!allowNoAuth || hasPartialUserAuth) {
		return nil, NewError(ErrMissingParameter)
	}

	version := q.Get("v")
	if version == "" {
		if noExplicitAuth && allowNoAuth {
			version = ApiVersion
		} else {
			return nil, NewError(ErrMissingParameter)
		}
	}
	if err := checkVersionCompatibility(version, ApiVersion); err != nil {
		return nil, err
	}

	client := q.Get("c")
	if client == "" {
		if noExplicitAuth && allowNoAuth {
			client = "proxy"
		} else {
			return nil, NewError(ErrMissingParameter)
		}
	}

	format := q.Get("f")
	if format == "" {
		format = "xml"
	}
	if format != "json" && format != "xml" && format != "jsonp" {
		err := NewError(ErrGeneric)
		err.Message = fmt.Sprintf("Invalid format: %s, must be 'json', 'xml', or 'jsonp'.", format)
		return nil, err
	}

	params := &Params{
		Username: q.Get("u"),
		Password: q.Get("p"),
		Token:    q.Get("t"),
		Salt:     q.Get("s"),
		ApiKey:   q.Get("apiKey"),
		Version:  version,
		Client:   client,
		Format:   format,
	}

	return params, nil
}

func parseVersionParts(ver string) (major, minor int, ok bool) {
	parts := strings.Split(ver, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, 0, false
	}
	maj, err := strconv.Atoi(parts[0])
	if err != nil || maj < 0 {
		return 0, 0, false
	}
	min, err := strconv.Atoi(parts[1])
	if err != nil || min < 0 {
		return 0, 0, false
	}
	if len(parts) == 3 {
		patch, err := strconv.Atoi(parts[2])
		if err != nil || patch < 0 {
			return 0, 0, false
		}
	}
	return maj, min, true
}

func checkVersionCompatibility(clientVer, serverVer string) *types.Error {
	cMaj, cMin, ok := parseVersionParts(clientVer)
	if !ok {
		e := NewError(ErrGeneric)
		e.Message = fmt.Sprintf("Invalid version: %s", clientVer)
		return e
	}
	sMaj, sMin, ok := parseVersionParts(serverVer)
	if !ok {
		return nil
	}
	if cMaj > sMaj {
		return NewError(ErrServerOutdated)
	}
	if cMaj < sMaj {
		return NewError(ErrClientOutdated)
	}
	if cMin > sMin {
		return NewError(ErrServerOutdated)
	}
	return nil
}
