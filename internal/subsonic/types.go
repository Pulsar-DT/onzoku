package subsonic

import "github.com/rapidfuge/onzoku/internal/types"

var (
	ServerName = "Onzoku"
	Version    = "dev"
	ApiVersion = "1.16.1"
	GitCommit  = "unknown"
	BuildDate  = "unknown"
	HelpURL    = "https://github.com/rapidfuge/onzoku"
)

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
	// ErrForbidden — non-admin on a PermAdmin route (Subsonic code 50: user not authorized).
	ErrForbidden    = ErrUnauthorized
	ErrDataNotFound = 70
)

func NewResponse(err *types.Error) *types.SubsonicResponse {
	if err != nil {
		return &types.SubsonicResponse{
			Status:        "failed",
			Version:       ApiVersion,
			Type:          ServerName,
			ServerVersion: Version,
			OpenSubsonic:  true,
			Error:         err,
		}
	} else {
		return &types.SubsonicResponse{
			Status:        "ok",
			Version:       ApiVersion,
			Type:          ServerName,
			ServerVersion: Version,
			OpenSubsonic:  true,
		}
	}
}

func NewError(errCode int) *types.Error {
	switch errCode {
	case ErrGeneric:
		return &types.Error{
			Code:    ErrGeneric,
			Message: "Generic error",
			HelpURL: HelpURL,
		}
	case ErrMissingParameter:
		return &types.Error{
			Code:    ErrMissingParameter,
			Message: "Missing parameter",
			HelpURL: HelpURL,
		}
	case ErrClientOutdated:
		return &types.Error{
			Code:    ErrClientOutdated,
			Message: "Client outdated",
			HelpURL: HelpURL,
		}
	case ErrServerOutdated:
		return &types.Error{
			Code:    ErrServerOutdated,
			Message: "Server outdated",
			HelpURL: HelpURL,
		}
	case ErrWrongCredentials:
		return &types.Error{
			Code:    ErrWrongCredentials,
			Message: "Invalid credentials",
			HelpURL: HelpURL,
		}
	case ErrTokenNotSupported:
		return &types.Error{
			Code:    ErrTokenNotSupported,
			Message: "Token authentication not supported",
			HelpURL: HelpURL,
		}
	case ErrAuthMethodNotSupported:
		return &types.Error{
			Code:    ErrAuthMethodNotSupported,
			Message: "Auth method not supported",
			HelpURL: HelpURL,
		}
	case ErrConflictingAuth:
		return &types.Error{
			Code:    ErrConflictingAuth,
			Message: "Conflicting authentication methods",
			HelpURL: HelpURL,
		}
	case ErrInvalidApiKey:
		return &types.Error{
			Code:    ErrInvalidApiKey,
			Message: "Invalid api key",
			HelpURL: HelpURL,
		}
	case ErrUnauthorized:
		return &types.Error{
			Code:    ErrUnauthorized,
			Message: "Unauthorized",
			HelpURL: HelpURL,
		}
	case ErrTrialOver:
		return &types.Error{
			Code:    ErrTrialOver,
			Message: "Trial period is over",
			HelpURL: HelpURL,
		}
	case ErrDataNotFound:
		return &types.Error{
			Code:    ErrDataNotFound,
			Message: "Data not found",
			HelpURL: HelpURL,
		}
	default:
		return &types.Error{
			Code:    errCode,
			Message: "Unknown error",
			HelpURL: HelpURL,
		}
	}
}
