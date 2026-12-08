package telemetry

import (
	"net/http"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// HTTPMiddleware instruments handlers that an http.ServeMux pattern routes
// to, such as the data-plane hooks: a server span per request, continuing
// the caller's trace, and the http.server.* metrics. Wrap each handler
// where it is registered, so the request carries its pattern: the span
// name and the http.route attribute are the route template
// ("GET /proxy/api/v1/endpoints/{endpoint_id}/jwks"), never the raw path,
// which holds endpoint and compute IDs. The metrics carry the method,
// scheme, protocol, status and route only; the path and query stay on the
// span.
func (t *Telemetry) HTTPMiddleware() func(http.Handler) http.Handler {
	return otelhttp.NewMiddleware("",
		otelhttp.WithTracerProvider(t.TracerProvider),
		otelhttp.WithMeterProvider(t.MeterProvider),
		otelhttp.WithPropagators(t.Propagator),
	)
}
