package records

import "context"

// AnnotationOptions are typed request-local representation options, never
// security grants. Metadata-only lookup terms need no target row fetch.
type AnnotationOptions struct {
	Formatted, AssociatedNavigation, LookupLogicalName bool
}

func (o AnnotationOptions) LookupRequested() bool {
	return o.AssociatedNavigation || o.LookupLogicalName
}

type annotationOptionsKey struct{}

func WithAnnotations(ctx context.Context, options AnnotationOptions) context.Context {
	return context.WithValue(ctx, annotationOptionsKey{}, options)
}

func RequestedAnnotations(ctx context.Context) AnnotationOptions {
	options, _ := ctx.Value(annotationOptionsKey{}).(AnnotationOptions)
	return options
}

type LookupIdentity struct {
	Navigation, LogicalName string
}
