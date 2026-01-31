package subsonic

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/ctag07/Lyra/internal/types"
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

func ParseParams(r *http.Request) (*Params, *types.Error) {

	if err := r.ParseForm(); err != nil {
		return nil, NewError(ErrGeneric)
	}
	q := r.Form

	// Can't have an API key and username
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

	// Check required params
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
		format = "xml" // default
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

	// Compare Major
	if cV[0] != sV[0] {
		return false
	}
	// Compare Minor
	if len(cV) > 1 && len(sV) > 1 {
		cMin, _ := strconv.Atoi(cV[1])
		sMin, _ := strconv.Atoi(sV[1])
		return cMin <= sMin
	}
	return true
}
