//! Writes what normalization found out about a subgraph, in the shape of the TypeScript results:
//! a Map is `{ "$map": [[key, value]] }` and a Set is `{ "$set": [value] }`, both in insertion order.
use subgraph::collections::SymMap;
use subgraph::model::{
    CacheWrite, Configuration, ConfigurationDetails, Costs, EntityCaching, Event, FieldSetUse, Operation, Provider, Subgraph, Warning,
};
use subgraph::text::coordinates;
use syntax::interner::{Interner, Sym};


use crate::json::Writer;

pub fn write_warnings(writer: &mut Writer, interner: &Interner, warnings: &[Warning]) {
    writer.open('[');
    for warning in warnings {
        writer.open('{');
        writer.key("message");
        writer.string(&warning.message);
        writer.key("subgraph");
        writer.string(interner.text(warning.subgraph));
        writer.close('}');
    }
    writer.close(']');
}

/// The fields of a subgraph, within an object that is already open. `schemas` is the text that `Subgraph::sdl` is a range of.
pub fn write_subgraph(writer: &mut Writer, interner: &Interner, schemas: &str, subgraph: &Subgraph) {
    writer.key("configuration");
    write_map(writer, &subgraph.configurations, |writer, configuration| {
        write_configuration(writer, interner, configuration);
    }, interner);
    writer.key("costs");
    write_costs(writer, interner, &subgraph.costs);
    writer.key("directives");
    write_names(writer, interner, subgraph.directive_names.as_slice());
    writer.key("isVersionTwo");
    writer.boolean(subgraph.is_version_two);
    writer.key("schema");
    writer.string(&schemas[subgraph.sdl.indices()]);
    writer.key("schemaNode");
    if subgraph.schema_sdl.is_empty() {
        writer.null();
    } else {
        writer.string(&subgraph.schema_sdl);
    }
}

pub fn write_names(writer: &mut Writer, interner: &Interner, names: &[Sym]) {
    writer.open('[');
    for name in names {
        writer.string(interner.text(*name));
    }
    writer.close(']');
}

fn write_set(writer: &mut Writer, interner: &Interner, names: &[Sym]) {
    writer.open('{');
    writer.key("$set");
    write_names(writer, interner, names);
    writer.close('}');
}

fn write_map<V>(writer: &mut Writer, map: &SymMap<V>, write: impl Fn(&mut Writer, &V), interner: &Interner) {
    writer.open('{');
    writer.key("$map");
    writer.open('[');
    for (position, key) in map.keys().iter().enumerate() {
        writer.open('[');
        writer.string(interner.text(*key));
        write(writer, map.value_at(position));
        writer.close(']');
    }
    writer.close(']');
    writer.close('}');
}

fn write_configuration(writer: &mut Writer, interner: &Interner, configuration: &Configuration) {
    let none = ConfigurationDetails::default();
    let details = configuration.details.as_deref().unwrap_or(&none);
    writer.open('{');
    if let Some(caching) = &details.caching {
        writer.key("entityCaching");
        write_caching(writer, interner, configuration.type_name, caching);
    }
    if details.is_interface_object.is_some() {
        writer.key("entityInterfaceConcreteTypeNames");
        write_set(writer, interner, &details.concrete_types);
    }
    if !details.events.is_empty() {
        writer.key("events");
        writer.open('[');
        for event in &details.events {
            write_event(writer, interner, event);
        }
        writer.close(']');
    }
    if !configuration.external_fields.is_empty() {
        writer.key("externalFieldNames");
        write_set(writer, interner, &configuration.external_fields);
    }
    writer.key("fieldNames");
    write_set(writer, interner, &configuration.fields);
    if let Some(is_interface_object) = details.is_interface_object {
        writer.key("isInterfaceObject");
        writer.boolean(is_interface_object);
    }
    writer.key("isRootNode");
    writer.boolean(configuration.is_root);
    write_field_sets(writer, interner, "keys", &configuration.keys);
    write_field_sets(writer, interner, "provides", &details.provides);
    if !details.fetch_reasons.is_empty() {
        writer.key("requireFetchReasonsFieldNames");
        write_names(writer, interner, &details.fetch_reasons);
    }
    write_field_sets(writer, interner, "requires", &details.requires);
    writer.key("typeName");
    writer.string(interner.text(configuration.type_name));
    writer.close('}');
}

fn write_field_sets(writer: &mut Writer, interner: &Interner, key: &str, uses: &[FieldSetUse]) {
    if uses.is_empty() {
        return;
    }
    writer.key(key);
    writer.open('[');
    for field_set in uses {
        writer.open('{');
        if !field_set.conditions.is_empty() {
            writer.key("conditions");
            writer.open('[');
            for condition in &field_set.conditions {
                writer.open('{');
                writer.key("fieldCoordinatesPath");
                let coordinates: Vec<&str> = condition.coordinates.iter().map(|path| path.as_str()).collect();
                writer.strings(&coordinates);
                writer.key("fieldPath");
                write_names(writer, interner, &condition.fields);
                writer.close('}');
            }
            writer.close(']');
        }
        if field_set.disable_entity_resolver {
            writer.key("disableEntityResolver");
            writer.boolean(true);
        }
        writer.key("fieldName");
        writer.string(interner.text(field_set.field));
        writer.key("selectionSet");
        writer.string(interner.text(field_set.selection_set));
        writer.close('}');
    }
    writer.close(']');
}

fn write_event(writer: &mut Writer, interner: &Interner, event: &Event) {
    let (provider, targets) = match event.provider {
        Provider::Kafka => ("kafka", "topics"),
        Provider::Nats => ("nats", "subjects"),
        Provider::Redis => ("redis", "channels"),
    };
    writer.open('{');
    if event.provider == Provider::Redis {
        writer.key(targets);
        write_names(writer, interner, &event.targets);
    }
    if event.has_cursor {
        writer.key("deliveryGuarantees");
        writer.open('{');
        writer.key("mode");
        writer.string("CURSOR");
        writer.close('}');
    }
    writer.key("fieldName");
    writer.string(interner.text(event.field));
    writer.key("providerId");
    writer.string(interner.text(event.provider_id));
    writer.key("providerType");
    writer.string(provider);
    if let Some(stream) = event.stream {
        writer.key("streamConfiguration");
        writer.open('{');
        writer.key("consumerInactiveThreshold");
        writer.number(stream.consumer_inactive_threshold);
        writer.key("consumerName");
        writer.string(interner.text(stream.consumer_name));
        writer.key("streamName");
        writer.string(interner.text(stream.stream_name));
        writer.close('}');
    }
    if event.provider != Provider::Redis {
        writer.key(targets);
        write_names(writer, interner, &event.targets);
    }
    writer.key("type");
    writer.string(interner.text(event.action));
    writer.close('}');
}

fn write_caching(writer: &mut Writer, interner: &Interner, type_name: Sym, caching: &EntityCaching) {
    writer.open('{');
    writer.key("cacheInvalidateConfigurations");
    write_cache_writes(writer, interner, &caching.invalidations, false);
    writer.key("cachePopulateConfigurations");
    write_cache_writes(writer, interner, &caching.populations, true);
    writer.key("cacheTagConfigurations");
    writer.open('[');
    for (field, format) in &caching.tags {
        writer.open('{');
        writer.key("fieldName");
        writer.string(interner.text(*field));
        writer.key("format");
        writer.string(interner.text(*format));
        writer.key("typeName");
        writer.string(interner.text(type_name));
        writer.close('}');
    }
    writer.close(']');
    writer.key("entityCacheConfigurations");
    writer.open('[');
    for cache in &caching.entities {
        writer.open('{');
        writer.key("includeHeaders");
        writer.boolean(cache.include_headers);
        writer.key("maxAgeSeconds");
        writer.number(cache.max_age);
        writer.key("notFoundCacheTtlSeconds");
        writer.number(cache.not_found_ttl);
        writer.key("partialCacheLoad");
        writer.boolean(cache.partial_load);
        writer.key("shadowMode");
        writer.boolean(cache.shadow_mode);
        writer.key("typeName");
        writer.string(interner.text(cache.type_name));
        writer.close('}');
    }
    writer.close(']');
    writer.close('}');
}

fn write_cache_writes(writer: &mut Writer, interner: &Interner, writes: &[CacheWrite], populates: bool) {
    writer.open('[');
    for write in writes {
        writer.open('{');
        writer.key("entityTypeName");
        writer.string(interner.text(write.entity));
        writer.key("fieldName");
        writer.string(interner.text(write.field));
        if populates {
            writer.key("maxAgeSeconds");
            writer.number(write.max_age);
        }
        writer.key("operationType");
        writer.string(operation_text(write.operation));
        writer.close('}');
    }
    writer.close(']');
}

fn operation_text(operation: Operation) -> &'static str {
    match operation {
        Operation::Mutation => "mutation",
        Operation::Query => "query",
        Operation::Subscription => "subscription",
    }
}

fn write_costs(writer: &mut Writer, interner: &Interner, costs: &Costs) {
    let number = |writer: &mut Writer, weight: &f64| writer.number(*weight);
    writer.open('{');
    writer.key("directiveArgumentWeights");
    write_map(writer, &costs.directive_arguments, number, interner);
    writer.key("fieldWeights");
    writer.open('{');
    writer.key("$map");
    writer.open('[');
    for field in &costs.fields {
        writer.open('[');
        writer.string(&coordinates(interner, field.type_name, field.field));
        writer.open('{');
        writer.key("argumentWeights");
        write_map(writer, &field.arguments, number, interner);
        writer.key("directiveArgumentWeights");
        write_map(writer, &field.directive_arguments, number, interner);
        writer.key("fieldName");
        writer.string(interner.text(field.field));
        writer.key("typeName");
        writer.string(interner.text(field.type_name));
        if let Some(weight) = field.weight {
            writer.key("weight");
            writer.number(weight);
        }
        writer.close('}');
        writer.close(']');
    }
    writer.close(']');
    writer.close('}');
    writer.key("listSizes");
    writer.open('{');
    writer.key("$map");
    writer.open('[');
    for size in &costs.list_sizes {
        writer.open('[');
        writer.string(&coordinates(interner, size.type_name, size.field));
        writer.open('{');
        if let Some(assumed_size) = size.assumed_size {
            writer.key("assumedSize");
            writer.number(assumed_size);
        }
        writer.key("fieldName");
        writer.string(interner.text(size.field));
        writer.key("requireOneSlicingArgument");
        writer.boolean(size.require_one_slicing_argument);
        writer.key("sizedFields");
        write_names(writer, interner, &size.sized_fields);
        writer.key("slicingArguments");
        write_names(writer, interner, &size.slicing_arguments);
        writer.key("typeName");
        writer.string(interner.text(size.type_name));
        writer.close('}');
        writer.close(']');
    }
    writer.close(']');
    writer.close('}');
    writer.key("typeWeights");
    write_map(writer, &costs.types, number, interner);
    writer.close('}');
}

