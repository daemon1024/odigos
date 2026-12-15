package services

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestActorContext(t *testing.T) {
	ctx := context.Background()
	assert.Equal(t, "", ActorFromContext(ctx), "no sign-in, no actor")
	assert.Equal(t, "dana@example.com", ActorFromContext(WithActor(ctx, "dana@example.com")))
	assert.Equal(t, ctx, WithActor(ctx, ""), "an empty actor leaves the context alone")
}

func TestOidcActorPrefersTheEmail(t *testing.T) {
	assert.Equal(t, "dana@example.com", OidcActor("dana@example.com", "dana", "Dana", "sub-1"))
	assert.Equal(t, "dana", OidcActor("", "dana", "Dana", "sub-1"))
	assert.Equal(t, "Dana", OidcActor("", "", "Dana", "sub-1"))
	assert.Equal(t, "sub-1", OidcActor("", "", "", "sub-1"))
}
