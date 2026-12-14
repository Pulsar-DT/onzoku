package subsonic

import (
	"context"

	"github.com/pulsar-dt/onzoku/internal/types"
)

type contextKey string

const (
	userKey   contextKey = "user"
	paramsKey contextKey = "params"
)

func NewContext(ctx context.Context, u *types.User, p *Params) context.Context {
	ctx = context.WithValue(ctx, userKey, u)
	ctx = context.WithValue(ctx, paramsKey, p)
	return ctx
}

func UserFromContext(ctx context.Context) *types.User {
	u, _ := ctx.Value(userKey).(*types.User)
	return u
}

func ParamsFromContext(ctx context.Context) *Params {
	p, _ := ctx.Value(paramsKey).(*Params)
	return p
}
