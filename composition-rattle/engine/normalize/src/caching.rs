//! Entity caching: `@openfed__entityCache`, `@openfed__cacheInvalidate`, `@openfed__cachePopulate` and `@cacheTag`.
use messages::errors;
use messages::warnings;
use subgraph::descriptions::is_space;
use subgraph::model::{CacheTags, CacheWrite, EntityCache, EntityCaching, Field, Operation, TypeDef, has};
use subgraph::text::{integer, is_base_scalar, ordinal, string_of};
use syntax::ast::{Kind, Member, Value};
use syntax::interner::Sym;
use syntax::names;

use crate::state::Normalizer;

/// `{$namespace.reference}`
struct Placeholder {
    namespace: String,
    reference: String,
}

fn is_name(text: &str) -> bool {
    let mut bytes = text.bytes();
    let starts = matches!(bytes.next(), Some(first) if first.is_ascii_alphabetic() || first == b'_');
    starts && bytes.all(|byte| byte.is_ascii_alphanumeric() || byte == b'_')
}

fn parse_placeholder(body: &str) -> Option<Placeholder> {
    let segments: Vec<&str> =
        body.trim_matches(is_space).strip_prefix('$')?.split('.').map(|segment| segment.trim_matches(is_space)).collect();
    // `$` and the name after it belong together.
    let is_adjacent = !body.trim_start_matches(is_space)[1..].starts_with(is_space);
    if segments.len() < 2 || !is_adjacent || !segments.iter().all(|segment| is_name(segment)) {
        return None;
    }
    Some(Placeholder { namespace: segments[0].to_string(), reference: segments[1..].join(".") })
}

/// Normalizes the white space within placeholders, so that formats that mean the same are equal.
fn parse_format(format: &str, messages: &mut Vec<String>) -> (String, Vec<Placeholder>) {
    let mut normalized = String::new();
    let mut placeholders = Vec::new();
    let mut has_unpaired_brace = false;
    let mut rest = format;
    while let Some(close) = rest.find('}') {
        let Some(open) = rest[..close].rfind('{') else {
            has_unpaired_brace = true;
            normalized.push_str(&rest[..close + 1]);
            rest = &rest[close + 1..];
            continue;
        };
        has_unpaired_brace |= rest[..open].contains('{');
        normalized.push_str(&rest[..open]);
        let body = &rest[open + 1..close];
        match parse_placeholder(body) {
            Some(placeholder) => {
                normalized.push_str(&["{$", &placeholder.namespace, ".", &placeholder.reference, "}"].concat());
                placeholders.push(placeholder);
            }
            None => {
                messages.push(errors::invalid_cache_tag_placeholder_error_message(body));
                normalized.push_str(&rest[open..close + 1]);
            }
        }
        rest = &rest[close + 1..];
    }
    normalized.push_str(rest);
    if has_unpaired_brace || rest.contains('{') {
        messages.push(errors::invalid_cache_tag_brace_error_message(format));
    }
    (normalized, placeholders)
}

impl Normalizer<'_> {
    fn invalid_cache_directive(&mut self, directive: Sym, coordinates: &str, message: &str) {
        let error = errors::invalid_directive_error(self.text(directive), coordinates, "1st", &[message]);
        self.errors.push(error);
    }

    fn caching(&mut self, type_name: Sym, is_root: bool) -> &mut EntityCaching {
        self.out.configuration(type_name, is_root).details_mut().caching.get_or_insert_with(EntityCaching::default)
    }

    pub fn collect_entity_cache(&mut self, definition: &TypeDef) {
        if !has(definition.known, names::OPENFED_ENTITY_CACHE) {
            return;
        }
        let name = definition.name;
        if !self.out.keys.contains(name) {
            let type_name = self.text(name).to_string();
            let message = errors::entity_cache_without_key_error_message(&type_name);
            self.invalid_cache_directive(names::OPENFED_ENTITY_CACHE, &type_name, &message);
            return;
        }
        if self.entity_caches.contains(name) {
            return;
        }
        let mut cache = EntityCache {
            type_name: name,
            max_age: 0.0,
            not_found_ttl: 0.0,
            include_headers: false,
            partial_load: false,
            shadow_mode: false,
        };
        let arguments = self.directives_named(definition.directives, names::OPENFED_ENTITY_CACHE)[0].arguments;
        for argument in self.ast.arguments_of(arguments) {
            match (argument.name, argument.value) {
                (names::MAX_AGE, Value::Int(text)) => cache.max_age = integer(self.text(text)),
                (names::NEGATIVE_CACHE_TTL, Value::Int(text)) => cache.not_found_ttl = integer(self.text(text)),
                (names::INCLUDE_HEADERS, Value::Boolean(value)) => cache.include_headers = value,
                (names::PARTIAL_CACHE_LOAD, Value::Boolean(value)) => cache.partial_load = value,
                (names::SHADOW_MODE, Value::Boolean(value)) => cache.shadow_mode = value,
                _ => {}
            }
        }
        let type_name = self.text(name).to_string();
        if cache.max_age <= 0.0 {
            let message = errors::max_age_not_positive_integer_error_message(&cache.max_age.to_string());
            self.invalid_cache_directive(names::OPENFED_ENTITY_CACHE, &type_name, &message);
        }
        if cache.not_found_ttl < 0.0 {
            let message =
                errors::negative_cache_ttl_not_non_negative_integer_error_message(cache.not_found_ttl as i64);
            self.invalid_cache_directive(names::OPENFED_ENTITY_CACHE, &type_name, &message);
        }
        if cache.max_age <= 0.0 || cache.not_found_ttl < 0.0 {
            return;
        }
        self.entity_caches.push(name, cache);
        self.caching(name, true).entities.push(cache);
    }

    /// Directives by which a mutation or subscription writes to the cache.
    pub fn read_cache_writes(&mut self, field: &Field) {
        let invalidates = self.read_cache_write(field, names::OPENFED_CACHE_INVALIDATE);
        let populates = self.read_cache_write(field, names::OPENFED_CACHE_POPULATE);
        if invalidates && populates {
            let coordinates = self.coordinates(field.parent, field.node.name);
            self.errors.push(errors::invalid_mutually_exclusive_cache_directives_error(&coordinates));
        }
    }

    /// Returns whether the field has the directive.
    fn read_cache_write(&mut self, field: &Field, directive: Sym) -> bool {
        if !has(field.node.known, directive) {
            return false;
        }
        let coordinates = self.coordinates(field.parent, field.node.name);
        let operation = match self.out.operation_of(field.parent) {
            Some(operation) if operation != Operation::Query => operation,
            _ => {
                let message = errors::invalid_mutation_or_subscription_field_coords_error_message(&coordinates);
                self.invalid_cache_directive(directive, &coordinates, &message);
                return true;
            }
        };
        let entity = field.node.of_type.name;
        let Some(cache) = self.entity_caches.get(entity).copied() else {
            let message = errors::invalid_entity_return_type_error_message(&coordinates, self.text(entity));
            self.invalid_cache_directive(directive, &coordinates, &message);
            return true;
        };
        let mut write = CacheWrite { entity, field: field.node.name, operation, max_age: cache.max_age };
        if directive == names::OPENFED_CACHE_INVALIDATE {
            self.caching(field.federated_parent, false).invalidations.push(write);
            return true;
        }
        let arguments = self.directives_named(field.node.directives, directive)[0].arguments;
        if let Some(max_age) = self.ast.arguments_of(arguments).first() {
            let text = match max_age.value {
                Value::Int(text) => self.text(text),
                _ => "null",
            };
            write.max_age = if text == "null" { 0.0 } else { integer(text) };
            if write.max_age <= 0.0 {
                let message = errors::max_age_not_positive_integer_error_message(text);
                self.invalid_cache_directive(directive, &coordinates, &message);
                return true;
            }
        }
        self.caching(field.federated_parent, false).populations.push(write);
        true
    }

    pub fn read_cache_tags(&mut self, position: usize) {
        let field = self.out.fields[position];
        if !has(field.node.known, names::CACHE_TAG) {
            return;
        }
        let coordinates = self.coordinates(field.parent, field.node.name);
        match self.out.operation_of(field.parent) {
            Some(Operation::Query) => {}
            Some(_) => {
                self.warn(warnings::unsupported_cache_tag_location_warning(&coordinates));
                return;
            }
            None => {
                let message = errors::non_root_field_cache_tag_error_message();
                self.invalid_cache_directive(names::CACHE_TAG, &coordinates, &message);
                return;
            }
        }
        let mut tags = CacheTags::default();
        let directives = self.directives_named(field.node.directives, names::CACHE_TAG).to_vec();
        for (number, directive) in directives.iter().enumerate() {
            let arguments = self.ast.arguments_of(directive.arguments);
            let format = arguments.iter().find(|argument| argument.name == names::FORMAT);
            let Some(format) = format.and_then(|format| string_of(format.value)) else {
                continue;
            };
            let mut messages: Vec<String> = Vec::new();
            let format = self.text(format);
            if format.trim_matches(is_space).is_empty() {
                messages.push(errors::blank_cache_tag_format_error_message());
            }
            let (normalized, placeholders) = parse_format(format, &mut messages);
            for placeholder in &placeholders {
                if let Err(message) = self.check_placeholder(&field, placeholder) {
                    messages.push(message);
                }
            }
            if !messages.is_empty() {
                let mut distinct: Vec<&str> = Vec::new();
                for message in &messages {
                    if !message.is_empty() && !distinct.contains(&message.as_str()) {
                        distinct.push(message);
                    }
                }
                if !distinct.is_empty() {
                    let error =
                        errors::invalid_directive_error("cacheTag", &coordinates, &ordinal(number + 1), &distinct);
                    self.errors.push(error);
                }
                continue;
            }
            let normalized = self.names.intern(&normalized);
            tags.formats.insert(normalized);
            for placeholder in &placeholders {
                let reference = self.names.intern(&placeholder.reference);
                tags.references.insert(reference);
            }
        }
        if tags.formats.is_empty() {
            return;
        }
        let caching = self.caching(field.federated_parent, false);
        for format in tags.formats.as_slice() {
            caching.tags.push((field.node.name, *format));
        }
        self.out.fields[position].cache_tags = self.out.cache_tags.len() as u32;
        self.out.cache_tags.push(tags);
    }

    /// The message is empty if the cause is reported without the directive too.
    fn check_placeholder(&self, field: &Field, placeholder: &Placeholder) -> Result<(), String> {
        if placeholder.namespace != "args" {
            return Err(errors::unsupported_field_cache_tag_namespace_error_message(&placeholder.namespace));
        }
        let reference = placeholder.reference.as_str();
        let value = self.resolve_reference(field, reference)?;
        let of_type = value.of_type;
        let is_leaf = is_base_scalar(of_type.name)
            || match self.type_named(of_type.name) {
                Some(definition) => matches!(definition.kind, Kind::Scalar | Kind::Enum),
                None => true,
            };
        if of_type.lists == 0 && is_leaf {
            return Ok(());
        }
        Err(errors::invalid_cache_tag_argument_type_error_message(reference, &self.type_text(of_type)))
    }

    /// Follows a path from an argument through input fields.
    fn resolve_reference(&self, field: &Field, reference: &str) -> Result<Member, String> {
        let segments: Vec<&str> = reference.split('.').collect();
        let arguments = self.ast.members_of(field.node.arguments);
        let Some(argument) = arguments.iter().find(|argument| self.text(argument.name) == segments[0]) else {
            return Err(errors::undefined_cache_tag_argument_error_message(reference));
        };
        let mut current = *argument;
        for (at, segment) in segments.iter().enumerate().skip(1) {
            let type_name = current.of_type.name;
            let named = self.type_named(type_name);
            if named.is_none() && !is_base_scalar(type_name) {
                return Err(String::new());
            }
            let is_input = named.is_some_and(|definition| definition.kind == Kind::Input);
            if current.of_type.lists > 0 || !is_input {
                return Err(errors::invalid_cache_tag_reference_error_message(
                    reference,
                    &self.type_text(current.of_type),
                    &segments[..at].join("."),
                ));
            }
            let found = self.names.find(segment).and_then(|segment| self.find_member(type_name, segment));
            let Some(found) = found else {
                return Err(errors::undefined_cache_tag_input_field_error_message(
                    segment,
                    self.text(type_name),
                    reference,
                ));
            };
            current = self.ast.members[found];
        }
        Ok(current)
    }
}
