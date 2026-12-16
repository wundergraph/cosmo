package logging

import (
	"io"
	"math"
	"os"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

const (
	requestIDField               = "request_id"
	traceIDField                 = "trace_id"
	batchRequestOperationIDField = "batched_request_operation_id"
	defaultFileMode              = 0640
)

type RequestIDKey struct{}

func New(pretty bool, development bool, stacktrace bool, level zapcore.LevelEnabler) *zap.Logger {
	return NewZapLogger(zapcore.AddSync(os.Stdout), pretty, development, stacktrace, level)
}

func zapBaseEncoderConfig() zapcore.EncoderConfig {
	ec := zap.NewProductionEncoderConfig()
	ec.EncodeDuration = zapcore.SecondsDurationEncoder
	ec.TimeKey = "time"
	return ec
}

func ZapJsonEncoder() zapcore.Encoder {
	ec := zapBaseEncoderConfig()
	ec.EncodeTime = func(t time.Time, enc zapcore.PrimitiveArrayEncoder) {
		nanos := t.UnixNano()
		millis := int64(math.Trunc(float64(nanos) / float64(time.Millisecond)))
		enc.AppendInt64(millis)
	}
	return zapcore.NewJSONEncoder(ec)
}

func zapConsoleEncoder() zapcore.Encoder {
	ec := zapBaseEncoderConfig()
	ec.ConsoleSeparator = " "
	ec.EncodeTime = zapcore.TimeEncoderOfLayout("15:04:05 PM")
	ec.EncodeLevel = zapcore.CapitalColorLevelEncoder
	return zapcore.NewConsoleEncoder(ec)
}

func attachBaseFields(logger *zap.Logger) *zap.Logger {
	host, err := os.Hostname()
	if err != nil {
		host = "unknown"
	}

	logger = logger.With(
		zap.String("hostname", host),
		zap.Int("pid", os.Getpid()),
	)

	return logger
}

func defaultZapCoreOptions(development bool, stacktrace bool) []zap.Option {
	var zapOpts []zap.Option

	if development {
		zapOpts = append(zapOpts, zap.AddCaller(), zap.Development())
	}

	if stacktrace {
		// Stacktrace is included on logs of ErrorLevel and above.
		zapOpts = append(zapOpts,
			zap.AddStacktrace(zap.ErrorLevel),
		)
	}

	return zapOpts
}

func NewZapLoggerWithCore(core zapcore.Core, development bool, stacktrace bool) *zap.Logger {
	zapLogger := zap.New(core, defaultZapCoreOptions(development, stacktrace)...)

	zapLogger = attachBaseFields(zapLogger)

	return zapLogger
}

// Standard streams can be pipes or consoles. Hide File.Sync from zap while
// still letting the logger drain any buffered or partially written records.
func logSink(sink zapcore.WriteSyncer) zapcore.WriteSyncer {
	if f, ok := sink.(*os.File); ok && (f == os.Stdout || f == os.Stderr) {
		return zapcore.AddSync(struct{ io.Writer }{f})
	}
	return sink
}

func NewZapLogger(syncer zapcore.WriteSyncer, pretty, development bool, stacktrace bool, level zapcore.LevelEnabler) *zap.Logger {
	var encoder zapcore.Encoder

	if pretty {
		encoder = zapConsoleEncoder()
	} else {
		encoder = ZapJsonEncoder()
	}

	c := zapcore.NewCore(
		encoder,
		logSink(syncer),
		level,
	)
	zapLogger := zap.New(c, defaultZapCoreOptions(development, stacktrace)...)
	zapLogger = attachBaseFields(zapLogger)

	return zapLogger
}

func NewZapAccessLogger(syncer zapcore.WriteSyncer, level zapcore.Level, development, pretty, stacktrace bool) *zap.Logger {
	if _, buffered := syncer.(*zapcore.BufferedWriteSyncer); !buffered {
		syncer = &coalescingWriteSyncer{sink: logSink(syncer)}
	}
	var encoder zapcore.Encoder

	if pretty {
		encoder = zapConsoleEncoder()
	} else {
		encoder = ZapJsonEncoder()
	}

	c := zapcore.NewCore(
		encoder,
		syncer,
		level,
	)
	zapLogger := zap.New(c, defaultZapCoreOptions(development, stacktrace)...)
	zapLogger = attachBaseFields(zapLogger)

	return zapLogger
}

type BufferedLogger struct {
	Logger              *zap.Logger
	bufferedWriteSyncer *zapcore.BufferedWriteSyncer
}

type BufferedLoggerOptions struct {
	WS            *os.File
	BufferSize    int
	FlushInterval time.Duration
	Development   bool
	Level         zapcore.Level
	Pretty        bool
	StackTrace    bool
}

func NewJSONZapBufferedLogger(options BufferedLoggerOptions) (*BufferedLogger, error) {
	fl := &BufferedLogger{}

	fl.bufferedWriteSyncer = &zapcore.BufferedWriteSyncer{
		WS:            logSink(options.WS),
		Size:          options.BufferSize,
		FlushInterval: options.FlushInterval,
	}

	fl.Logger = NewZapAccessLogger(fl.bufferedWriteSyncer, options.Level, options.Development, options.Pretty, options.StackTrace)

	return fl, nil
}

func (f *BufferedLogger) Close() error {
	return f.bufferedWriteSyncer.Stop()
}

func NewLogFile(path string, fileMode os.FileMode) (*os.File, error) {
	if fileMode == 0 {
		fileMode = defaultFileMode
	}

	return os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, fileMode)
}

func WithRequestID(reqID string) zap.Field {
	return zap.String(requestIDField, reqID)
}

func WithBatchedRequestOperationID(id string) zap.Field {
	return zap.String(batchRequestOperationIDField, id)
}

func WithTraceID(traceId string) zap.Field {
	return zap.String(traceIDField, traceId)
}
