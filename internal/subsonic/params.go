package subsonic

import (
	"fmt"
	"net/http"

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
	q := r.URL.Query()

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
	client := q.Get("c")
	if version == "" {
		return nil, NewError(ErrMissingParameter)
	}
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
