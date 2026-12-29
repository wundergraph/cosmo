//! Writes composed graphs.
use subgraph::model::{Subgraph, Warning};
use scopes::AllOf;
use supergraph::{FieldConfiguration, FilterCondition, FilterValue, Schemas};
use syntax::interner::{Interner, Sym};

use crate::json::Writer;
use crate::subgraphs::{write_names, write_subgraph, write_warnings};

pub fn write_failure(writer: &mut Writer, interner: &Interner, errors: &[String], warnings: &[Warning]) {
    writer.key("errors");
    let errors: Vec<&str> = errors.iter().map(|error| error.as_str()).collect();
    writer.strings(&errors);
    writer.key("success");
    writer.boolean(false);
    writer.key("warnings");
    write_warnings(writer, interner, warnings);
}

/// The fields of a composed graph, within an object that is already open.
pub fn write_composition(
    writer: &mut Writer,
    interner: &Interner,
    schemas: &Schemas,
    subgraphs: &[Subgraph],
    subgraph_schemas: &str,
    warnings: &[Warning],
) {
    writer.key("clientSchema");
    writer.string(&schemas.client);
    writer.key("directives");
    write_names(writer, interner, &schemas.directives);
    writer.key("fieldConfigurations");
    writer.open('[');
    for field in &schemas.fields {
        write_field(writer, interner, field);
    }
    writer.close(']');
    writer.key("routerSchema");
    writer.string(&schemas.router);
    writer.key("shouldIncludeClientSchema");
    writer.boolean(schemas.should_include_client_schema);
    writer.key("subgraphs");
    writer.open('[');
    for subgraph in subgraphs {
        writer.open('{');
        writer.key("name");
        writer.string(interner.text(subgraph.name));
        write_subgraph(writer, interner, subgraph_schemas, subgraph);
        writer.close('}');
    }
    writer.close(']');
    writer.key("success");
    writer.boolean(true);
    writer.key("warnings");
    write_warnings(writer, interner, warnings);
}

fn write_scopes(writer: &mut Writer, interner: &Interner, alternatives: &[AllOf]) {
    writer.open('[');
    for all_of in alternatives {
        writer.open('[');
        for scope in all_of {
            writer.string(interner.text(Sym(*scope)));
        }
        writer.close(']');
    }
    writer.close(']');
}

fn write_field(writer: &mut Writer, interner: &Interner, field: &FieldConfiguration) {
    writer.open('{');
    writer.key("argumentNames");
    write_names(writer, interner, &field.arguments);
    writer.key("fieldName");
    writer.string(interner.text(field.field));
    if let Some(authorization) = &field.authorization {
        writer.key("requiredScopes");
        write_scopes(writer, interner, &authorization.all);
        writer.key("requiredScopesByOR");
        write_scopes(writer, interner, &authorization.any);
        writer.key("requiresAuthentication");
        writer.boolean(authorization.requires_authentication);
    }
    if let Some(filter) = &field.filter {
        writer.key("subscriptionFilterCondition");
        write_condition(writer, interner, filter);
    }
    writer.key("typeName");
    writer.string(interner.text(field.type_name));
    writer.close('}');
}

fn write_condition(writer: &mut Writer, interner: &Interner, condition: &FilterCondition) {
    writer.open('{');
    match condition {
        FilterCondition::And(conditions) | FilterCondition::Or(conditions) => {
            writer.key(if matches!(condition, FilterCondition::And(_)) { "and" } else { "or" });
            writer.open('[');
            for condition in conditions {
                write_condition(writer, interner, condition);
            }
            writer.close(']');
        }
        FilterCondition::Not(condition) => {
            writer.key("not");
            write_condition(writer, interner, condition);
        }
        FilterCondition::In { field_path, values } => {
            writer.key("in");
            writer.open('{');
            writer.key("fieldPath");
            write_names(writer, interner, field_path);
            writer.key("values");
            writer.open('[');
            for value in values {
                match value {
                    FilterValue::Null => writer.null(),
                    FilterValue::Boolean(value) => writer.boolean(*value),
                    FilterValue::Number(value) => writer.number(*value),
                    FilterValue::Text(text) => writer.string(interner.text(*text)),
                }
            }
            writer.close(']');
            writer.close('}');
        }
    }
    writer.close('}');
}
