// Package telemetry sets up OpenTelemetry traces for GenAI calls and metrics
// exported in Prometheus format.
package telemetry

import (
	"context"
	"fmt"
	"net/http"
	"time"

	promclient "github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

type Config struct {
	ServiceName    string
	OTLPEndpoint   string
	ExportInterval time.Duration
}

type Telemetry struct {
	Tracer    trace.Tracer
	Metrics   http.Handler

	Requests  metric.Int64Counter
	Latency   metric.Float64Histogram
	Tokens    metric.Int64Counter
	Cost      metric.Float64Counter
	CacheHits metric.Int64Counter
	Guardrail metric.Int64Counter

	tracerProvider *sdktrace.TracerProvider
	meterProvider  *sdkmetric.MeterProvider
}

// Setup builds providers. Without an OTLP endpoint traces go nowhere, but the
// Prometheus endpoint still works.
func Setup(ctx context.Context, cfg Config) (*Telemetry, error) {
	t := &Telemetry{Tracer: noop.NewTracerProvider().Tracer("llm-gateway")}
	if cfg.ServiceName == "" {
		cfg.ServiceName = "llm-gateway"
	}

	if cfg.OTLPEndpoint != "" {
		exp, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpoint(cfg.OTLPEndpoint), otlptracehttp.WithInsecure())
		if err != nil {
			return nil, fmt.Errorf("otlp exporter: %w", err)
		}
		tp := sdktrace.NewTracerProvider(
			sdktrace.WithBatcher(exp, sdktrace.WithBatchTimeout(2*time.Second)),
			sdktrace.WithResource(resource.NewWithAttributes(
				semconv.SchemaURL,
				semconv.ServiceName(cfg.ServiceName),
			)),
			sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(1.0))),
		)
		t.tracerProvider = tp
		t.Tracer = tp.Tracer("llm-gateway")
	}

	reg := promclient.NewRegistry()
	reg.MustRegister(promclient.NewGoCollector())
	exporter, err := otelprom.New(otelprom.WithRegisterer(reg))
	if err != nil {
		return nil, fmt.Errorf("prometheus exporter: %w", err)
	}
	mp := sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(exporter),
		sdkmetric.WithResource(resource.NewWithAttributes(semconv.SchemaURL, semconv.ServiceName(cfg.ServiceName))),
	)
	t.meterProvider = mp
	t.Metrics = promhttp.HandlerFor(reg, promhttp.HandlerOpts{})

	m := mp.Meter("llm-gateway")
	if t.Requests, err = m.Int64Counter("gateway.requests",
		metric.WithDescription("Requests handled by the gateway"),
		metric.WithUnit("{request}")); err != nil {
		return nil, err
	}
	if t.Latency, err = m.Float64Histogram("gateway.request.duration",
		metric.WithDescription("End-to-end gateway latency"),
		metric.WithUnit("s")); err != nil {
		return nil, err
	}
	if t.Tokens, err = m.Int64Counter("gateway.tokens",
		metric.WithDescription("Tokens processed by direction"),
		metric.WithUnit("{token}")); err != nil {
		return nil, err
	}
	if t.Cost, err = m.Float64Counter("gateway.cost.usd",
		metric.WithDescription("Provider spend attributed by the gateway"),
		metric.WithUnit("USD")); err != nil {
		return nil, err
	}
	if t.CacheHits, err = m.Int64Counter("gateway.cache.requests",
		metric.WithDescription("Cache lookups by result"),
		metric.WithUnit("{lookup}")); err != nil {
		return nil, err
	}
	if t.Guardrail, err = m.Int64Counter("gateway.guardrail.findings",
		metric.WithDescription("Guardrail findings by stage and type"),
		metric.WithUnit("{finding}")); err != nil {
		return nil, err
	}
	return t, nil
}

func (t *Telemetry) Shutdown(ctx context.Context) {
	if t.tracerProvider != nil {
		_ = t.tracerProvider.Shutdown(ctx)
	}
	if t.meterProvider != nil {
		_ = t.meterProvider.Shutdown(ctx)
	}
}

// Common attribute helpers keep names aligned with the OpenTelemetry GenAI
// semantic conventions.

func AttrModel(model string) attribute.KeyValue {
	return attribute.String("gen_ai.request.model", model)
}

func AttrProvider(p string) attribute.KeyValue {
	return attribute.String("gen_ai.system", p)
}

func AttrOperation(op string) attribute.KeyValue {
	return attribute.String("gen_ai.operation.name", op)
}

func AttrUsage(in, out int) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.Int("gen_ai.usage.input_tokens", in),
		attribute.Int("gen_ai.usage.output_tokens", out),
	}
}
