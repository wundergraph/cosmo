package execution_config

import (
	"fmt"
	"strconv"
	"strings"

	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
)

// contextRouterCompatibilityVersion is the first router compatibility version whose configs can carry context metadata.
const contextRouterCompatibilityVersion = 2

// ValidateContextMetadata rejects a config that carries context providers or arguments in any variant
// while its compatibility version is lower than contextRouterCompatibilityVersion.
// Feature flag variants have no version of their own, so the version of the config must cover them.
func ValidateContextMetadata(config *nodev1.RouterConfig) error {
	if routerCompatibilityVersion(config.GetCompatibilityVersion()) >= contextRouterCompatibilityVersion {
		return nil
	}
	if id := contextDataSourceID(config.GetEngineConfig()); id != "" {
		return contextMetadataVersionError(config.GetCompatibilityVersion(), "the base graph", id)
	}
	for name, featureFlag := range config.GetFeatureFlagConfigs().GetConfigByFeatureFlagName() {
		if id := contextDataSourceID(featureFlag.GetEngineConfig()); id != "" {
			return contextMetadataVersionError(config.GetCompatibilityVersion(), fmt.Sprintf("the feature flag %q", name), id)
		}
	}
	return nil
}

// routerCompatibilityVersion returns 0 for an empty or malformed compatibility version.
func routerCompatibilityVersion(compatibilityVersion string) int64 {
	segment, _, _ := strings.Cut(compatibilityVersion, ":")
	version, err := strconv.ParseInt(segment, 10, 32)
	if err != nil {
		return 0
	}
	return version
}

func contextDataSourceID(engineConfig *nodev1.EngineConfiguration) string {
	for _, dataSource := range engineConfig.GetDatasourceConfigurations() {
		if len(dataSource.GetContextProviders()) > 0 || len(dataSource.GetContextArguments()) > 0 {
			return dataSource.GetId()
		}
	}
	return ""
}

func contextMetadataVersionError(compatibilityVersion, variant, dataSourceID string) error {
	return fmt.Errorf(
		"the data source %q of %s carries context metadata, which requires the router compatibility version %d or higher, but the config declares %q",
		dataSourceID, variant, contextRouterCompatibilityVersion, compatibilityVersion,
	)
}
