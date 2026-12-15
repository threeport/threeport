package v0

import "context"

// CallerIdentity is the mTLS peer identity extracted from a request's
// client cert.
type CallerIdentity struct {
	CommonName         string
	Organization       string
	OrganizationalUnit string
}

// callerIdentityKey is the context key the CallerIdentity is stored under.
type callerIdentityKey struct{}

// Caller returns the CallerIdentity attached to ctx, or the zero value
// when no peer cert was on the request.
func Caller(ctx context.Context) CallerIdentity {
	id, _ := ctx.Value(callerIdentityKey{}).(CallerIdentity)
	return id
}

// WithCaller returns a child context carrying id as the mTLS peer identity.
func WithCaller(ctx context.Context, id CallerIdentity) context.Context {
	return context.WithValue(ctx, callerIdentityKey{}, id)
}

// The core API proxies a request for a module API with its own client
// certificate, so the module sees the control plane as the peer.  The proxy
// names the caller it forwards the request for in these headers, and a module
// API trusts them only from a control plane peer.
const (
	// ForwardedCallerHeader marks a request the core API forwarded.
	ForwardedCallerHeader = "X-Threeport-Forwarded-Caller"
	// ForwardedCallerCommonNameHeader is the common name of the forwarded caller.
	ForwardedCallerCommonNameHeader = "X-Threeport-Forwarded-Caller-Common-Name"
	// ForwardedCallerOrganizationHeader is the organization of the forwarded caller.
	ForwardedCallerOrganizationHeader = "X-Threeport-Forwarded-Caller-Organization"
	// ForwardedCallerOrganizationalUnitHeader is the organizational unit of the forwarded caller.
	ForwardedCallerOrganizationalUnitHeader = "X-Threeport-Forwarded-Caller-Organizational-Unit"
)

// ForwardedCallerHeaders lists every header that names a forwarded caller.
var ForwardedCallerHeaders = []string{
	ForwardedCallerHeader,
	ForwardedCallerCommonNameHeader,
	ForwardedCallerOrganizationHeader,
	ForwardedCallerOrganizationalUnitHeader,
}

// forwardedCallerKey is the context key a forwarded CallerIdentity is stored under.
type forwardedCallerKey struct{}

// WithForwardedCaller returns a child context carrying id as the caller a
// control plane peer forwarded the request for.
func WithForwardedCaller(ctx context.Context, id CallerIdentity) context.Context {
	return context.WithValue(ctx, forwardedCallerKey{}, id)
}

// RequestCaller returns the caller a request acts for: the caller the core
// API forwarded it for, when it did, and the peer otherwise.
func RequestCaller(ctx context.Context) CallerIdentity {
	if id, ok := ctx.Value(forwardedCallerKey{}).(CallerIdentity); ok {
		return id
	}
	return Caller(ctx)
}
