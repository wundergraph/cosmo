package graphqlmetrics

import (
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// LogPrefix starts every log message about sending GraphQL metrics to the collector,
// so that all of them can be found with a single search.
const LogPrefix = "graphql_metrics: "

// newExportLogger returns a logger that adds LogPrefix to its messages and writes all of them,
// debug included, whatever the log level of the router is. The generic exporter is shared with
// Prometheus, so neither can be done in the exporter itself.
func newExportLogger(logger *zap.Logger) *zap.Logger {
	return logger.WithOptions(zap.WrapCore(func(core zapcore.Core) zapcore.Core {
		return &exportLogCore{Core: core}
	}))
}

type exportLogCore struct {
	zapcore.Core
}

func (c *exportLogCore) Enabled(zapcore.Level) bool {
	return true
}

func (c *exportLogCore) With(fields []zapcore.Field) zapcore.Core {
	return &exportLogCore{Core: c.Core.With(fields)}
}

// Check adds this core instead of asking the wrapped one, which would drop entries below its level.
func (c *exportLogCore) Check(entry zapcore.Entry, checked *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	return checked.AddCore(entry, c)
}

func (c *exportLogCore) Write(entry zapcore.Entry, fields []zapcore.Field) error {
	entry.Message = LogPrefix + entry.Message
	return c.Core.Write(entry, fields)
}
