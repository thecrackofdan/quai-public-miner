package miningdiag

import (
	"context"
	"github.com/dominant-strategies/go-quai/common"
)

// Scope is local diagnostic metadata only. It never enters the wire or guards.
type Scope struct {
	Request common.Hash
	Epoch   uint64
}
type scopeKey struct{}

func WithScope(ctx context.Context, s Scope) context.Context {
	return context.WithValue(ctx, scopeKey{}, s)
}
func ScopeFrom(ctx context.Context) Scope { s, _ := ctx.Value(scopeKey{}).(Scope); return s }
