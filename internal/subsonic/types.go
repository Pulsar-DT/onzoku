package subsonic

var (
	ServerName = "LyraDev"
	Version    = "dev"
	ApiVersion = "1.16.1"
	GitCommit  = "unknown"
	BuildDate  = "unknown"
)

type Response struct {
	Status        string `json:"status" xml:"status,attr"`
	Version       string `json:"version" xml:"version,attr"`
	Type          string `json:"type" xml:"type,attr"`
	ServerVersion string `json:"serverVersion" xml:"serverVersion,attr"`
	OpenSubsonic  bool   `json:"openSubsonic" xml:"openSubsonic,attr"`
	Error         Error  `json:"error,omitempty" xml:"error,attr,omitempty"`
}

func NewResponse(err *Error) *Response {
	if err != nil {
		return &Response{
			Status:        "failed",
			Version:       ApiVersion,
			Type:          ServerName,
			ServerVersion: Version,
			OpenSubsonic:  true,
			Error:         *err,
		}
	} else {
		return &Response{
			Status:        "ok",
			Version:       ApiVersion,
			Type:          ServerName,
			ServerVersion: Version,
			OpenSubsonic:  true,
		}
	}
}

type Error struct {
	Code    int    `json:"code" xml:"code,attr"`
	Message string `json:"message,omitempty" xml:"message,attr,omitempty"`
	HelpUrl string `json:"helpUrl,omitempty" xml:"helpUrl,attr,omitempty"`
}

const (
	ErrGeneric                = 0
	ErrMissingParameter       = 10
	ErrClientOutdated         = 20
	ErrServerOutdated         = 30
	ErrWrongCredentials       = 40
	ErrTokenNotSupported      = 41
	ErrAuthMethodNotSupported = 42
	ErrConflictingAuth        = 43
	ErrInvalidApiKey          = 44
	ErrUnauthorized           = 50
	ErrTrialOver              = 60
	ErrDataNotFound           = 70
)
