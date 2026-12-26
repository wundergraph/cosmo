package trace

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/wundergraph/cosmo/router/pkg/otel/otelconfig"
	"github.com/wundergraph/cosmo/router/pkg/trace/attributeprocessor"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.uber.org/zap"

	_ "google.golang.org/grpc/encoding/gzip" // Required for gzip support over grpc
)

var (
	tp *sdktrace.TracerProvider
)

type (
	ProviderConfig struct {
		Logger            *zap.Logger
		Config            *Config
		ServiceInstanceID string
		IPAnonymization   *attributeprocessor.IPAnonymizationConfig
		// SanitizeUTF8 configures sanitization of invalid UTF-8 sequences in span attribute values
		SanitizeUTF8 *attributeprocessor.SanitizeUTF8Config
		// MemoryExporter is used for testing purposes
		MemoryExporter sdktrace.SpanExporter
		// DiscardEndedAttributes is set if no module can read the attributes of a span after its end.
		// Keeping them creates garbage for every request.
		DiscardEndedAttributes bool
	}
)

func createExporter(log *zap.Logger, exp *ExporterConfig) (sdktrace.SpanExporter, error) {
	u, err := url.Parse(exp.Endpoint)
	if err != nil {
		return nil, fmt.Errorf("invalid OpenTelemetry endpoint: %w", err)
	}
	var exporter sdktrace.SpanExporter
	// Just support OTLP and gRPC for now. Jaeger has native OTLP support.
	switch exp.Exporter {
	case otelconfig.ExporterOTLPHTTP:
		opts := []otlptracehttp.Option{
			// Includes host and port
			otlptracehttp.WithEndpoint(u.Host),
		}

		if u.Scheme != "https" {
			opts = append(opts, otlptracehttp.WithInsecure())
		}

		if len(exp.Headers) > 0 {
			opts = append(opts, otlptracehttp.WithHeaders(exp.Headers))
		}
		if len(exp.HTTPPath) > 0 {
			opts = append(opts, otlptracehttp.WithURLPath(exp.HTTPPath))
		}
		exporter, err = newOTLPExporter(context.Background(), newOTLPHTTPClient(opts...))
	case otelconfig.ExporterOTLPGRPC:
		opts := []otlptracegrpc.Option{
			// Includes host and port
			otlptracegrpc.WithEndpoint(u.Host),
			otlptracegrpc.WithCompressor("gzip"),
		}

		if u.Scheme != "https" {
			opts = append(opts, otlptracegrpc.WithInsecure())
		}

		if len(exp.Headers) > 0 {
			opts = append(opts, otlptracegrpc.WithHeaders(exp.Headers))
		}
		if len(exp.HTTPPath) > 0 {
			log.Warn("Otlptracegrpc exporter doesn't support arbitrary paths", zap.String("path", exp.HTTPPath))
		}
		exporter, err = newOTLPExporter(context.Background(), otlptracegrpc.NewClient(opts...))
	default:
		return nil, fmt.Errorf("unknown exporter type: %s", exp.Exporter)
	}

	if err != nil {
		return nil, err
	}

	log.Info("Tracer enabled", zap.String("exporter", string(exp.Exporter)), zap.String("endpoint", exp.Endpoint), zap.String("path", exp.HTTPPath))

	return exporter, nil
}

// NewTracerProvider returns a provider with spans of the SDK. The router uses NewProvider.
func NewTracerProvider(ctx context.Context, config *ProviderConfig) (*sdktrace.TracerProvider, error) {
	p, err := NewProvider(ctx, config)
	if err != nil {
		return nil, err
	}
	return p.TracerProvider, nil
}

// NewProvider returns a provider with spans that are encoded when they end.
func NewProvider(ctx context.Context, config *ProviderConfig) (_ *Provider, err error) {
	r, err := resource.New(ctx,
		resource.WithAttributes(semconv.ServiceNameKey.String(config.Config.Name)),
		resource.WithAttributes(semconv.ServiceVersionKey.String(config.Config.Version)),
		resource.WithAttributes(semconv.ServiceInstanceID(config.ServiceInstanceID)),
		resource.WithAttributes(config.Config.ResourceAttributes...),
		resource.WithProcessPID(),
		resource.WithOSType(),
		resource.WithTelemetrySDK(),
		resource.WithHost(),
	)
	if err != nil {
		return nil, err
	}

	// The SDK also does this, but the spans of the router do not get their resource from it.
	r, err = resource.Merge(resource.Environment(), r)
	if err != nil {
		otel.Handle(err)
	}

	limits := sdktrace.SpanLimits{
		// Avoid misuse of attributes.
		AttributeValueLengthLimit: 3 * 1024, // 3KB
		// Based on the default values from the OpenTelemetry specification.
		AttributeCountLimit:         sdktrace.DefaultAttributeCountLimit,
		EventCountLimit:             sdktrace.DefaultEventCountLimit,
		LinkCountLimit:              sdktrace.DefaultLinkCountLimit,
		AttributePerEventCountLimit: sdktrace.DefaultEventCountLimit,
		AttributePerLinkCountLimit:  sdktrace.DefaultAttributePerLinkCountLimit,
	}
	opts := []sdktrace.TracerProviderOption{
		// Set the sampling rate based on the parent span to 100%
		sdktrace.WithRawSpanLimits(limits),
		// Record information about this application in a Resource.
		sdktrace.WithResource(r),
	}

	samplingRate := headSamplingRate(config)
	sampler := sdktrace.TraceIDRatioBased(samplingRate)
	if config.Config.ParentBasedSampler {
		// By default, when the parent span is sampled, the child span will be sampled.
		sampler = sdktrace.ParentBased(sampler)
	}
	opts = append(opts, sdktrace.WithSampler(sampler))
	rec := &recorder{resource: r, sampler: sampler, limits: limits, discardEndedAttributes: config.DiscardEndedAttributes}

	// Rename new semconv attribute keys (v1.40.0) back to old names (v1.17–v1.21)
	// so downstream systems that query by old names continue to work.
	// Must be registered before attribute transformers (e.g. IP redaction)
	// because those match on old key names.
	processors := routerProcessor{&semconvProcessor{}}
	defer func() {
		if err != nil {
			// Exporters that were created before the error have goroutines and connections.
			err = errors.Join(err, processors.Shutdown(ctx))
		}
	}()

	// Build list of attribute transformers based on config
	var transformers []attributeprocessor.AttributeTransformer

	// The orders of the transformers indicate the priority.
	if config.IPAnonymization != nil && config.IPAnonymization.Enabled {
		redactTransformer, err := attributeprocessor.RedactKeys(SensitiveAttributes, config.IPAnonymization.Method)
		if err != nil {
			return nil, err
		}
		transformers = append(transformers, redactTransformer)
	}
	if config.SanitizeUTF8 != nil && config.SanitizeUTF8.Enabled {
		transformers = append(transformers, attributeprocessor.SanitizeUTF8(config.SanitizeUTF8, config.Logger))
	}

	rec.transformers = transformers
	if len(transformers) > 0 {
		processors = append(processors, attributeprocessor.NewAttributeProcessor(transformers...))
	}

	// unencoded is set if an exporter needs the spans of the SDK.
	unencoded := false
	if config.Config.Enabled {

		// Either memory exporter or the configured exporters are used.
		if config.MemoryExporter != nil {
			exporter := config.MemoryExporter
			if config.Config.TestErrorHandler != nil {
				exporter = &errorLoggingExporter{
					wrapped: exporter,
					handler: config.Config.TestErrorHandler,
				}
			}
			processor := sdktrace.NewSimpleSpanProcessor(exporter)
			processors = append(processors, processor)
			rec.processors = append(rec.processors, processor)
		} else {
			for _, exp := range config.Config.Exporters {
				if exp.Disabled {
					continue
				}

				// Default to OTLP HTTP
				if exp.Exporter == "" {
					exp.Exporter = otelconfig.ExporterOTLPHTTP
				}

				exporter, err := createExporter(config.Logger, exp)
				if err != nil {
					config.Logger.Error("creating exporter", zap.Error(err))
					return nil, err
				}

				batchTimeout := exp.BatchTimeout
				if batchTimeout <= 0 {
					batchTimeout = DefaultBatchTimeout
				}

				exportTimeout := exp.ExportTimeout
				if exportTimeout == 0 {
					exportTimeout = DefaultExportTimeout
				}

				if exporter, ok := exporter.(*otlpExporter); ok {
					// Exporters with a sampling rate only receive the recorded traces selected by it, including the
					// traces recorded because an upstream service sampled them.
					var sampler sdktrace.Sampler
					if rate := ExporterSamplingRate(exp); rate < 1 {
						sampler = sdktrace.TraceIDRatioBased(rate)
					}
					batcher := newOTLPBatcher(exporter, r, batchTimeout, exportTimeout, sampler)
					rec.batchers = append(rec.batchers, batcher)
					processors = append(processors, batcher)
					continue
				}
				unencoded = true

				// Always be sure to batch in production.
				var processor sdktrace.SpanProcessor = sdktrace.NewBatchSpanProcessor(exporter,
					sdktrace.WithBatchTimeout(batchTimeout),
					sdktrace.WithExportTimeout(exportTimeout),
					sdktrace.WithMaxExportBatchSize(512),
					sdktrace.WithMaxQueueSize(2048),
				)

				// Exporters with a sampling rate only receive the recorded traces selected by it, including the
				// traces recorded because an upstream service sampled them.
				if rate := ExporterSamplingRate(exp); rate < 1 {
					processor = newTraceIDSamplingProcessor(processor, rate)
				}

				processors = append(processors, processor)
			}
		}

	}

	opts = append(opts, sdktrace.WithSpanProcessor(processors))
	tp := newProvider(sdktrace.NewTracerProvider(opts...), rec)
	if unencoded {
		tp.recorder = nil
	}

	// Don't set globals when we use the router in tests.
	// In practice, setting them globally only makes sense for module development.
	if config.MemoryExporter == nil {
		otel.SetTracerProvider(tp.TracerProvider)
	}

	return tp, nil
}
