package services

import "context"

type actorContextKey struct{}

// WithActor records who is making the request, for APIs that store a display
// name with what a person did (who started, stopped or kept something).
func WithActor(ctx context.Context, actor string) context.Context {
	if actor == "" {
		return ctx
	}
	return context.WithValue(ctx, actorContextKey{}, actor)
}

// ActorFromContext is the request's signed-in user, or "" when the UI runs
// without sign-in.
func ActorFromContext(ctx context.Context) string {
	actor, _ := ctx.Value(actorContextKey{}).(string)
	return actor
}

// OidcActor picks the display name of a signed-in user from the ID token's
// claims: the email, then the preferred username, the name, and the subject.
func OidcActor(email, preferredUsername, name, subject string) string {
	for _, value := range []string{email, preferredUsername, name, subject} {
		if value != "" {
			return value
		}
	}
	return ""
}
