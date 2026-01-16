package subsonic

import "net/http"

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

func ParseParams(r *http.Request) (*Params, *Error) {
	q := r.URL.Query()

	hasApiKey := q.Has("apiKey")
	hasPassword := q.Has("u") && (q.Has("p") || (q.Has("t") && q.Has("s")))

	if hasApiKey && hasPassword {
		return nil, &Error{
			Code:    ErrConflictingAuth,
			Message: "Cannot authenticate with user/pass and api key at the same time.",
		}
	}

	if !hasApiKey && !hasPassword {
		return nil, &Error{
			Code:    ErrMissingParameter,
			Message: "Missing authentication parameters",
		}
	}

	// Check required params
	version := q.Get("v")
	client := q.Get("c")
	if version == "" {
		return nil, &Error{
			Code:    ErrMissingParameter,
			Message: "Required parameter 'v' is missing",
		}
	}
	if client == "" {
		return nil, &Error{
			Code:    ErrMissingParameter,
			Message: "Required parameter 'c' is missing",
		}
	}

	format := q.Get("f")
	if format == "" {
		format = "xml" // default
	}
	if format != "json" && format != "xml" && format != "jsonp" {
		return nil, &Error{
			Code:    ErrGeneric,
			Message: "Unsupported format, use 'json' or 'xml'",
		}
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
