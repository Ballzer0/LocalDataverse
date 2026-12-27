package records

import "context"

type formattedValuesKey struct{}

// WithFormattedValues opts a record read into computing display labels.
// This is a request-local representation option, not a security grant.
func WithFormattedValues(ctx context.Context) context.Context {
	return context.WithValue(ctx, formattedValuesKey{}, true)
}

func WantsFormattedValues(ctx context.Context) bool {
	requested, _ := ctx.Value(formattedValuesKey{}).(bool)
	return requested
}
