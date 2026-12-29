// Writes what normalization found out about a subgraph, in the shape of the TypeScript results:
// a Map is `{ "$map": [[key, value]] }` and a Set is `{ "$set": [value] }`, both in insertion order.
package interchange

import (
	"unsafe"

	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

func WriteWarnings(writer *Writer, interner *syntax.Interner, warnings []subgraph.Warning) {
	writer.Open('[')
	for index := range warnings {
		warning := &warnings[index]
		writer.Open('{')
		writer.Key("message")
		writer.String(warning.Message)
		writer.Key("subgraph")
		writer.String(interner.Text(warning.Subgraph))
		writer.Close('}')
	}
	writer.Close(']')
}

// The fields of a subgraph, within an object that is already open. `schemas` is the text that `Subgraph::sdl` is a range of.
func WriteSubgraph(writer *Writer, interner *syntax.Interner, schemas []byte, subgraph_ *subgraph.Subgraph) {
	writer.Key("configuration")
	writeMap(writer, &subgraph_.Configurations, func(writer *Writer, configuration *subgraph.Configuration) {
		writeConfiguration(writer, interner, configuration)
	}, interner)
	writer.Key("costs")
	writeCosts(writer, interner, &subgraph_.Costs)
	writer.Key("directives")
	WriteNames(writer, interner, subgraph_.DirectiveNames.AsSlice())
	writer.Key("isVersionTwo")
	writer.Boolean(subgraph_.IsVersionTwo)
	writer.Key("schema")
	// A view instead of a copy, like `&schemas[..]` in Rattle: the text is not changed while it is written.
	schema := schemas[subgraph_.Sdl.Start:subgraph_.Sdl.End]
	writer.String(unsafe.String(unsafe.SliceData(schema), len(schema)))
	writer.Key("schemaNode")
	if len(subgraph_.SchemaSdl) == 0 {
		writer.Null()
	} else {
		writer.String(subgraph_.SchemaSdl)
	}
}

func WriteNames(writer *Writer, interner *syntax.Interner, names []syntax.Sym) {
	writer.Open('[')
	for _, name := range names {
		writer.String(interner.Text(name))
	}
	writer.Close(']')
}

func writeSet(writer *Writer, interner *syntax.Interner, names []syntax.Sym) {
	writer.Open('{')
	writer.Key("$set")
	WriteNames(writer, interner, names)
	writer.Close('}')
}

func writeMap[V any](writer *Writer, map_ *subgraph.SymMap[V], write func(*Writer, *V), interner *syntax.Interner) {
	writer.Open('{')
	writer.Key("$map")
	writer.Open('[')
	for position, key := range map_.Keys() {
		writer.Open('[')
		writer.String(interner.Text(key))
		write(writer, map_.ValueAt(position))
		writer.Close(']')
	}
	writer.Close(']')
	writer.Close('}')
}

func writeConfiguration(writer *Writer, interner *syntax.Interner, configuration *subgraph.Configuration) {
	none := subgraph.ConfigurationDetails{}
	details := &none
	if configuration.Details != nil {
		details = configuration.Details
	}
	writer.Open('{')
	if details.HasCaching {
		caching := &details.Caching
		writer.Key("entityCaching")
		writeCaching(writer, interner, configuration.TypeName, caching)
	}
	if details.HasIsInterfaceObject {
		writer.Key("entityInterfaceConcreteTypeNames")
		writeSet(writer, interner, details.ConcreteTypes)
	}
	if len(details.Events) != 0 {
		writer.Key("events")
		writer.Open('[')
		for index := range details.Events {
			writeEvent(writer, interner, &details.Events[index])
		}
		writer.Close(']')
	}
	if len(configuration.ExternalFields) != 0 {
		writer.Key("externalFieldNames")
		writeSet(writer, interner, configuration.ExternalFields)
	}
	writer.Key("fieldNames")
	writeSet(writer, interner, configuration.Fields)
	if details.HasIsInterfaceObject {
		isInterfaceObject := details.IsInterfaceObject
		writer.Key("isInterfaceObject")
		writer.Boolean(isInterfaceObject)
	}
	writer.Key("isRootNode")
	writer.Boolean(configuration.IsRoot)
	writeFieldSets(writer, interner, "keys", configuration.Keys)
	writeFieldSets(writer, interner, "provides", details.Provides)
	if len(details.FetchReasons) != 0 {
		writer.Key("requireFetchReasonsFieldNames")
		WriteNames(writer, interner, details.FetchReasons)
	}
	writeFieldSets(writer, interner, "requires", details.Requires)
	writer.Key("typeName")
	writer.String(interner.Text(configuration.TypeName))
	writer.Close('}')
}

func writeFieldSets(writer *Writer, interner *syntax.Interner, key string, uses []subgraph.FieldSetUse) {
	if len(uses) == 0 {
		return
	}
	writer.Key(key)
	writer.Open('[')
	for index := range uses {
		fieldSet := &uses[index]
		writer.Open('{')
		if len(fieldSet.Conditions) != 0 {
			writer.Key("conditions")
			writer.Open('[')
			for index := range fieldSet.Conditions {
				condition := &fieldSet.Conditions[index]
				writer.Open('{')
				writer.Key("fieldCoordinatesPath")
				coordinates := condition.Coordinates
				writer.Strings(coordinates)
				writer.Key("fieldPath")
				WriteNames(writer, interner, condition.Fields)
				writer.Close('}')
			}
			writer.Close(']')
		}
		if fieldSet.DisableEntityResolver {
			writer.Key("disableEntityResolver")
			writer.Boolean(true)
		}
		writer.Key("fieldName")
		writer.String(interner.Text(fieldSet.Field))
		writer.Key("selectionSet")
		writer.String(interner.Text(fieldSet.SelectionSet))
		writer.Close('}')
	}
	writer.Close(']')
}

func writeEvent(writer *Writer, interner *syntax.Interner, event *subgraph.Event) {
	var provider, targets string
	switch event.Provider {
	case subgraph.ProviderKafka:
		provider, targets = "kafka", "topics"
	case subgraph.ProviderNats:
		provider, targets = "nats", "subjects"
	case subgraph.ProviderRedis:
		provider, targets = "redis", "channels"
	}
	writer.Open('{')
	if event.Provider == subgraph.ProviderRedis {
		writer.Key(targets)
		WriteNames(writer, interner, event.Targets)
	}
	if event.HasCursor {
		writer.Key("deliveryGuarantees")
		writer.Open('{')
		writer.Key("mode")
		writer.String("CURSOR")
		writer.Close('}')
	}
	writer.Key("fieldName")
	writer.String(interner.Text(event.Field))
	writer.Key("providerId")
	writer.String(interner.Text(event.ProviderID))
	writer.Key("providerType")
	writer.String(provider)
	if event.HasStream {
		stream := event.Stream
		writer.Key("streamConfiguration")
		writer.Open('{')
		writer.Key("consumerInactiveThreshold")
		writer.Number(stream.ConsumerInactiveThreshold)
		writer.Key("consumerName")
		writer.String(interner.Text(stream.ConsumerName))
		writer.Key("streamName")
		writer.String(interner.Text(stream.StreamName))
		writer.Close('}')
	}
	if event.Provider != subgraph.ProviderRedis {
		writer.Key(targets)
		WriteNames(writer, interner, event.Targets)
	}
	writer.Key("type")
	writer.String(interner.Text(event.Action))
	writer.Close('}')
}

func writeCaching(writer *Writer, interner *syntax.Interner, typeName syntax.Sym, caching *subgraph.EntityCaching) {
	writer.Open('{')
	writer.Key("cacheInvalidateConfigurations")
	writeCacheWrites(writer, interner, caching.Invalidations, false)
	writer.Key("cachePopulateConfigurations")
	writeCacheWrites(writer, interner, caching.Populations, true)
	writer.Key("cacheTagConfigurations")
	writer.Open('[')
	for _, tag := range caching.Tags {
		field, format := tag[0], tag[1]
		writer.Open('{')
		writer.Key("fieldName")
		writer.String(interner.Text(field))
		writer.Key("format")
		writer.String(interner.Text(format))
		writer.Key("typeName")
		writer.String(interner.Text(typeName))
		writer.Close('}')
	}
	writer.Close(']')
	writer.Key("entityCacheConfigurations")
	writer.Open('[')
	for index := range caching.Entities {
		cache := &caching.Entities[index]
		writer.Open('{')
		writer.Key("includeHeaders")
		writer.Boolean(cache.IncludeHeaders)
		writer.Key("maxAgeSeconds")
		writer.Number(cache.MaxAge)
		writer.Key("notFoundCacheTtlSeconds")
		writer.Number(cache.NotFoundTTL)
		writer.Key("partialCacheLoad")
		writer.Boolean(cache.PartialLoad)
		writer.Key("shadowMode")
		writer.Boolean(cache.ShadowMode)
		writer.Key("typeName")
		writer.String(interner.Text(cache.TypeName))
		writer.Close('}')
	}
	writer.Close(']')
	writer.Close('}')
}

func writeCacheWrites(writer *Writer, interner *syntax.Interner, writes []subgraph.CacheWrite, populates bool) {
	writer.Open('[')
	for index := range writes {
		write := &writes[index]
		writer.Open('{')
		writer.Key("entityTypeName")
		writer.String(interner.Text(write.Entity))
		writer.Key("fieldName")
		writer.String(interner.Text(write.Field))
		if populates {
			writer.Key("maxAgeSeconds")
			writer.Number(write.MaxAge)
		}
		writer.Key("operationType")
		writer.String(operationText(write.Operation))
		writer.Close('}')
	}
	writer.Close(']')
}

func operationText(operation subgraph.Operation) string {
	switch operation {
	case subgraph.OperationMutation:
		return "mutation"
	case subgraph.OperationQuery:
		return "query"
	case subgraph.OperationSubscription:
		return "subscription"
	}
	panic("unreachable")
}

func writeCosts(writer *Writer, interner *syntax.Interner, costs *subgraph.Costs) {
	number := func(writer *Writer, weight *float64) { writer.Number(*weight) }
	writer.Open('{')
	writer.Key("directiveArgumentWeights")
	writeMap(writer, &costs.DirectiveArguments, number, interner)
	writer.Key("fieldWeights")
	writer.Open('{')
	writer.Key("$map")
	writer.Open('[')
	for index := range costs.Fields {
		field := &costs.Fields[index]
		writer.Open('[')
		writer.String(subgraph.Coordinates(interner, field.TypeName, field.Field))
		writer.Open('{')
		writer.Key("argumentWeights")
		writeMap(writer, &field.Arguments, number, interner)
		writer.Key("directiveArgumentWeights")
		writeMap(writer, &field.DirectiveArguments, number, interner)
		writer.Key("fieldName")
		writer.String(interner.Text(field.Field))
		writer.Key("typeName")
		writer.String(interner.Text(field.TypeName))
		if field.HasWeight {
			weight := field.Weight
			writer.Key("weight")
			writer.Number(weight)
		}
		writer.Close('}')
		writer.Close(']')
	}
	writer.Close(']')
	writer.Close('}')
	writer.Key("listSizes")
	writer.Open('{')
	writer.Key("$map")
	writer.Open('[')
	for index := range costs.ListSizes {
		size := &costs.ListSizes[index]
		writer.Open('[')
		writer.String(subgraph.Coordinates(interner, size.TypeName, size.Field))
		writer.Open('{')
		if size.HasAssumedSize {
			assumedSize := size.AssumedSize
			writer.Key("assumedSize")
			writer.Number(assumedSize)
		}
		writer.Key("fieldName")
		writer.String(interner.Text(size.Field))
		writer.Key("requireOneSlicingArgument")
		writer.Boolean(size.RequireOneSlicingArgument)
		writer.Key("sizedFields")
		WriteNames(writer, interner, size.SizedFields)
		writer.Key("slicingArguments")
		WriteNames(writer, interner, size.SlicingArguments)
		writer.Key("typeName")
		writer.String(interner.Text(size.TypeName))
		writer.Close('}')
		writer.Close(']')
	}
	writer.Close(']')
	writer.Close('}')
	writer.Key("typeWeights")
	writeMap(writer, &costs.Types, number, interner)
	writer.Close('}')
}
