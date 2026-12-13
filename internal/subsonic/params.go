package subsonic

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/rapidfuge/onzoku/internal/types"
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

	if hasApiKey && hasPassword {
		return nil, NewError(ErrConflictingAuth)
	}

	if !hasApiKey && !hasPassword {
		return nil, NewError(ErrMissingParameter)
	}

	version := q.Get("v")
	if version == "" {
		return nil, NewError(ErrMissingParameter)
	}
	if !isVersionCompatible(version, ApiVersion) {
		return nil, NewError(ErrClientOutdated)
	}

	client := q.Get("c")
	if client == "" {
		return nil, NewError(ErrMissingParameter)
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

func isVersionCompatible(clientVer, serverVer string) bool {
	cV := strings.Split(clientVer, ".")
	sV := strings.Split(serverVer, ".")

	if cV[0] != sV[0] {
		return false
	}
	if len(cV) > 1 && len(sV) > 1 {
		cMin, _ := strconv.Atoi(cV[1])
		sMin, _ := strconv.Atoi(sV[1])
		return cMin <= sMin
	}
	return true
}
