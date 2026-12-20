//! Event-driven subgraphs: fields that publish to or subscribe to Kafka, NATS or Redis.
use messages::composite::{
    invalid_delivery_guarantees_input_fields_error_message, invalid_root_type_field_events_directives_error_message,
};
use messages::errors;
use messages::warnings;
use subgraph::builtins::is_event_directive;
use subgraph::collections::SymSet;
use subgraph::model::{Event, Extension, Field, Operation, Provider, StreamConfiguration, TypeDef, has};
use subgraph::text::{integer, string_of, texts};
use syntax::ast::{Argument, Directive, Kind, Member, Value};
use syntax::interner::Sym;
use syntax::names;

use crate::arguments::print_value;
use crate::state::Normalizer;

const DEFAULT_THRESHOLD: f64 = 30.0;
const MAX_THRESHOLD: f64 = 2147483647.0;

fn push_new(names: &mut Vec<Sym>, name: Sym) {
    if !names.contains(&name) {
        names.push(name);
    }
}

/// The text of a string that isn't empty.
fn filled_string(value: Value) -> Option<Sym> {
    string_of(value).filter(|text| *text != names::EMPTY)
}

/// The names in every `{{ args.name }}` of a template.
fn template_references(template: &str) -> Vec<&str> {
    let mut references = Vec::new();
    let mut rest = template;
    while let Some(open) = rest.find("{{") {
        rest = &rest[open + 1..];
        let inside = rest[1..].trim_start_matches(subgraph::descriptions::is_space);
        let Some(reference) = inside.strip_prefix("args.") else {
            continue;
        };
        let is_name = |byte: u8| byte.is_ascii_alphanumeric() || byte == b'_';
        let length = reference.bytes().take_while(|byte| is_name(*byte)).count();
        let after = reference[length..].trim_start_matches(subgraph::descriptions::is_space);
        if length > 0 && after.starts_with("}}") {
            references.push(&reference[..length]);
            rest = &after[2..];
        }
    }
    references
}

/// Where the subjects of an event stand.
struct Source {
    provider: Provider,
    action: Sym,
    argument: Sym,
    is_list: bool,
}

fn source_of(directive: Sym) -> Source {
    let (provider, action, argument, is_list) = match directive {
        names::EDFS_KAFKA_PUBLISH => (Provider::Kafka, names::PUBLISH, names::TOPIC, false),
        names::EDFS_KAFKA_SUBSCRIBE => (Provider::Kafka, names::SUBSCRIBE, names::TOPICS, true),
        names::EDFS_NATS_PUBLISH => (Provider::Nats, names::PUBLISH, names::SUBJECT, false),
        names::EDFS_NATS_REQUEST => (Provider::Nats, names::REQUEST, names::SUBJECT, false),
        names::EDFS_NATS_SUBSCRIBE => (Provider::Nats, names::SUBSCRIBE, names::SUBJECTS, true),
        names::EDFS_REDIS_PUBLISH => (Provider::Redis, names::PUBLISH, names::CHANNEL, false),
        _ => (Provider::Redis, names::SUBSCRIBE, names::CHANNELS, true),
    };
    Source { provider, action, argument, is_list }
}

impl Normalizer<'_> {
    pub fn validate_subscription_filter_location(&mut self, node: &Member, federated_parent: Sym) {
        if !has(node.known, names::SUBSCRIPTION_FILTER) {
            return;
        }
        if self.out.operation_of(federated_parent) != Some(Operation::Subscription) {
            let coordinates = self.coordinates(federated_parent, node.name);
            self.errors.push(errors::invalid_subscription_filter_location_error(&coordinates));
        }
    }

    pub fn collect_events(&mut self, field: &Field) {
        for position in field.node.directives.indices() {
            let directive = self.ast.directives[position];
            if !is_event_directive(directive.name) {
                continue;
            }
            let mut messages: Vec<String> = Vec::new();
            let event = self.read_event(field, &directive, &mut messages);
            if messages.is_empty() {
                self.events.entry(field.federated_parent).push(event);
                continue;
            }
            let messages: Vec<&str> = messages.iter().map(|message| message.as_str()).collect();
            let error = errors::invalid_event_directive_error(
                self.text(directive.name),
                &self.coordinates(field.federated_parent, field.node.name),
                &messages,
            );
            self.errors.push(error);
        }
    }

    fn read_event(&mut self, field: &Field, directive: &Directive, messages: &mut Vec<String>) -> Event {
        let source = source_of(directive.name);
        let mut event = Event {
            field: field.node.name,
            provider: source.provider,
            provider_id: names::DEFAULT,
            action: source.action,
            targets: Vec::new(),
            stream: None,
            has_cursor: false,
        };
        let mut stream = StreamConfiguration {
            consumer_inactive_threshold: DEFAULT_THRESHOLD,
            consumer_name: names::EMPTY,
            stream_name: names::EMPTY,
        };
        for position in directive.arguments.indices() {
            let argument = self.ast.arguments[position];
            match argument.name {
                names::PROVIDER_ID => match filled_string(argument.value) {
                    Some(provider_id) => event.provider_id = provider_id,
                    None => messages.push(String::from(errors::INVALID_EVENT_PROVIDER_ID_ERROR_MESSAGE)),
                },
                names::STREAM_CONFIGURATION if directive.name == names::EDFS_NATS_SUBSCRIBE => {
                    self.read_stream_configuration(argument.value, &mut stream, messages);
                }
                names::DELIVERY_GUARANTEES if directive.name == names::EDFS_KAFKA_SUBSCRIBE => {
                    event.has_cursor = self.read_delivery_guarantees(argument.value, messages);
                }
                name if name == source.argument => {
                    self.read_targets(field, &argument, source.is_list, &mut event.targets, messages);
                }
                _ => {}
            }
        }
        if directive.name == names::EDFS_NATS_SUBSCRIBE && messages.is_empty() {
            self.limit_threshold(&mut stream);
            if stream.consumer_name != names::EMPTY && stream.stream_name != names::EMPTY {
                event.stream = Some(stream);
            }
        }
        event
    }

    fn limit_threshold(&mut self, stream: &mut StreamConfiguration) {
        if stream.consumer_inactive_threshold < 0.0 {
            stream.consumer_inactive_threshold = DEFAULT_THRESHOLD;
            self.warn(warnings::consumer_inactive_threshold_invalid_value_warning("The value has been set to 30."));
        } else if stream.consumer_inactive_threshold > MAX_THRESHOLD {
            stream.consumer_inactive_threshold = 0.0;
            self.warn(warnings::consumer_inactive_threshold_invalid_value_warning(
                "The value has been set to 0. This means the consumer will remain indefinitely active until its manual deletion.",
            ));
        }
    }

    fn read_targets(
        &self,
        field: &Field,
        argument: &Argument,
        is_list: bool,
        targets: &mut Vec<Sym>,
        messages: &mut Vec<String>,
    ) {
        let name = self.text(argument.name);
        if !is_list {
            match filled_string(argument.value) {
                Some(target) => {
                    self.check_template(field, target, messages);
                    targets.push(target);
                }
                None => messages.push(errors::invalid_event_subject_error_message(name)),
            }
            return;
        }
        let Value::List(items) = argument.value else {
            messages.push(errors::invalid_event_subjects_error_message(name));
            return;
        };
        for item in self.ast.items_of(items) {
            let Some(target) = filled_string(*item) else {
                messages.push(errors::invalid_event_subjects_item_error_message(name));
                return;
            };
            self.check_template(field, target, messages);
            targets.push(target);
        }
    }

    /// A template may only refer to arguments of its field.
    fn check_template(&self, field: &Field, template: Sym, messages: &mut Vec<String>) {
        let arguments = self.ast.members_of(field.node.arguments);
        let mut undefined: Vec<&str> = Vec::new();
        for reference in template_references(self.text(template)) {
            let is_defined = arguments.iter().any(|argument| self.text(argument.name) == reference);
            if !is_defined && !undefined.contains(&reference) {
                undefined.push(reference);
                messages.push(errors::undefined_event_subjects_argument_error_message(reference));
            }
        }
    }

    /// Returns whether the mode is `CURSOR`.
    fn read_delivery_guarantees(&mut self, value: Value, messages: &mut Vec<String>) -> bool {
        self.uses_delivery_guarantees = true;
        let Value::Object(fields) = value else {
            return false;
        };
        let mut mode = None;
        let mut invalid_mode: Option<String> = None;
        let mut duplicates: Vec<Sym> = Vec::new();
        let mut invalid: Vec<Sym> = Vec::new();
        for field in self.ast.arguments_of(fields) {
            if field.name != names::MODE {
                push_new(&mut invalid, field.name);
            } else if mode.is_some() || invalid_mode.is_some() {
                push_new(&mut duplicates, field.name);
            } else if let Value::Enum(name @ (names::OFF_UPPER | names::CURSOR_UPPER)) = field.value {
                mode = Some(name);
            } else {
                invalid_mode = Some(print_value(self.ast, self.names, field.value));
            }
        }
        if duplicates.is_empty() && invalid.is_empty() && invalid_mode.is_none() {
            return mode == Some(names::CURSOR_UPPER);
        }
        messages.push(invalid_delivery_guarantees_input_fields_error_message(
            &texts(self.names, &duplicates),
            &texts(self.names, &invalid),
            invalid_mode.as_deref(),
        ));
        false
    }

    fn read_stream_configuration(
        &mut self,
        value: Value,
        stream: &mut StreamConfiguration,
        messages: &mut Vec<String>,
    ) {
        self.uses_stream_configuration = true;
        let fields = match value {
            Value::Object(fields) if !fields.is_empty() => fields,
            _ => {
                messages.push(String::from(errors::INVALID_NATS_STREAM_INPUT_ERROR_MESSAGE));
                return;
            }
        };
        let mut is_valid = true;
        let mut defined: Vec<Sym> = Vec::new();
        let mut unknown: Vec<Sym> = Vec::new();
        let mut duplicates: Vec<Sym> = Vec::new();
        let mut invalid: Vec<Sym> = Vec::new();
        for field in self.ast.arguments_of(fields) {
            let name = field.name;
            if !matches!(name, names::CONSUMER_INACTIVE_THRESHOLD | names::CONSUMER_NAME | names::STREAM_NAME) {
                push_new(&mut unknown, name);
                continue;
            }
            if defined.contains(&name) {
                push_new(&mut duplicates, name);
                continue;
            }
            defined.push(name);
            match (name, field.value) {
                (names::CONSUMER_INACTIVE_THRESHOLD, Value::Int(text)) => {
                    stream.consumer_inactive_threshold = integer(self.text(text));
                }
                (names::CONSUMER_INACTIVE_THRESHOLD, value) => {
                    messages.push(errors::invalid_argument_value_error_message(
                        &print_value(self.ast, self.names, value),
                        "edfs__NatsStreamConfiguration",
                        "consumerInactiveThreshold",
                        "Int",
                    ));
                    is_valid = false;
                }
                (_, value) => match filled_string(value) {
                    Some(text) if name == names::CONSUMER_NAME => stream.consumer_name = text,
                    Some(text) => stream.stream_name = text,
                    None => push_new(&mut invalid, name),
                },
            }
        }
        let mut missing = vec![names::CONSUMER_NAME, names::STREAM_NAME];
        missing.retain(|name| !defined.contains(name));
        is_valid &= unknown.is_empty() && duplicates.is_empty() && invalid.is_empty();
        if !is_valid || !missing.is_empty() {
            messages.push(errors::invalid_nats_stream_input_fields_error_message(
                &texts(self.names, &missing),
                &texts(self.names, &duplicates),
                &texts(self.names, &invalid),
                &texts(self.names, &unknown),
            ));
        }
    }

    pub fn validate_event_driven_subgraph(&mut self) {
        let mut findings = Findings::default();
        for position in 0..self.out.types.len() {
            let definition = self.out.types[position];
            let is_checked_elsewhere =
                matches!(definition.name, names::EDFS_PUBLISH_RESULT | names::EDFS_NATS_STREAM_CONFIGURATION);
            if is_checked_elsewhere || definition.kind != Kind::Object {
                continue;
            }
            if definition.is_root {
                self.check_root_type(&definition, &mut findings);
                continue;
            }
            match self.key_fields.get(definition.name) {
                Some(key_fields) => self.check_entity(&definition, key_fields, &mut findings),
                None => findings.non_entities.push(definition.name),
            }
        }
        let mut messages: Vec<String> = Vec::new();
        if !self.is_publish_result_valid() {
            messages.push(String::from(errors::INVALID_EDFS_PUBLISH_RESULT_OBJECT_ERROR_MESSAGE));
        }
        if has(self.event_directives, names::EDFS_NATS_SUBSCRIBE) {
            if self.uses_stream_configuration && !self.is_stream_configuration_valid() {
                messages.push(String::from(errors::INVALID_NATS_STREAM_CONFIGURATION_DEFINITION_ERROR_MESSAGE));
            }
            self.remove_type(names::EDFS_NATS_STREAM_CONFIGURATION);
        }
        if has(self.event_directives, names::EDFS_KAFKA_SUBSCRIBE) {
            if self.uses_delivery_guarantees && !self.are_delivery_guarantees_valid() {
                messages.push(String::from(errors::INVALID_DELIVERY_GUARANTEES_DEFINITION_ERROR_MESSAGE));
            }
            if self.uses_delivery_guarantees && !self.is_delivery_guarantee_mode_valid() {
                messages.push(String::from(errors::INVALID_DELIVERY_GUARANTEE_MODE_DEFINITION_ERROR_MESSAGE));
            }
            self.remove_type(names::COSMO_STREAMS_DELIVERY_GUARANTEES);
            self.remove_type(names::COSMO_STREAMS_DELIVERY_GUARANTEE_MODE);
        }
        self.report(findings, messages);
    }

    fn report(&mut self, findings: Findings, mut messages: Vec<String>) {
        fn borrowed(pairs: &[(String, String)]) -> Vec<(&str, &str)> {
            pairs.iter().map(|(first, second)| (first.as_str(), second.as_str())).collect()
        }
        if !findings.root_fields.is_empty() {
            let fields: Vec<(String, Vec<&str>)> = findings
                .root_fields
                .iter()
                .map(|(coordinates, directives)| (coordinates.clone(), texts(self.names, directives)))
                .collect();
            messages.push(invalid_root_type_field_events_directives_error_message(&fields));
        }
        if !findings.mutation_types.is_empty() {
            messages.push(errors::invalid_event_driven_mutation_response_type_error_message(&borrowed(
                &findings.mutation_types,
            )));
        }
        if !findings.response_types.is_empty() {
            messages.push(errors::invalid_root_type_field_response_types_event_driven_error_message(&borrowed(
                &findings.response_types,
            )));
        }
        if !findings.resolvable_keys.is_empty() {
            let keys: Vec<(&str, Vec<&str>)> = findings
                .resolvable_keys
                .iter()
                .map(|(entity, keys)| (self.names.text(*entity), texts(self.names, keys)))
                .collect();
            messages.push(errors::invalid_key_field_sets_event_driven_error_message(&keys));
        }
        if !findings.non_external_key_fields.is_empty() {
            messages.push(errors::non_external_key_field_names_event_driven_error_message(&borrowed(
                &findings.non_external_key_fields,
            )));
        }
        if !findings.non_key_fields.is_empty() {
            messages.push(errors::non_key_field_names_event_driven_error_message(&borrowed(&findings.non_key_fields)));
        }
        if !findings.non_entities.is_empty() {
            let types = texts(self.names, &findings.non_entities);
            messages.push(errors::non_key_composing_object_type_names_event_driven_error_message(&types));
        }
        if !messages.is_empty() {
            let messages: Vec<&str> = messages.iter().map(|message| message.as_str()).collect();
            self.errors.push(errors::invalid_event_driven_graph_error(&messages));
        }
    }

    fn check_root_type(&self, definition: &TypeDef, findings: &mut Findings) {
        let Some(operation) = self.out.operation_of(definition.name) else {
            return;
        };
        let is_valid = |directive: Sym| match operation {
            Operation::Mutation => matches!(
                directive,
                names::EDFS_KAFKA_PUBLISH
                    | names::EDFS_NATS_PUBLISH
                    | names::EDFS_NATS_REQUEST
                    | names::EDFS_REDIS_PUBLISH
            ),
            Operation::Query => directive == names::EDFS_NATS_REQUEST,
            Operation::Subscription => matches!(
                directive,
                names::EDFS_KAFKA_SUBSCRIBE | names::EDFS_NATS_SUBSCRIBE | names::EDFS_REDIS_SUBSCRIBE
            ),
        };
        for field in self.out.fields_of(definition) {
            let coordinates = self.coordinates(field.parent, field.node.name);
            let defined: Vec<Sym> = (names::EDFS_KAFKA_PUBLISH.0..=names::EDFS_REDIS_SUBSCRIBE.0)
                .map(Sym)
                .filter(|directive| has(field.node.known, *directive))
                .collect();
            let invalid: Vec<Sym> = defined.iter().copied().filter(|directive| !is_valid(*directive)).collect();
            if defined.is_empty() || !invalid.is_empty() {
                findings.root_fields.push((coordinates.clone(), invalid));
            }
            let of_type = field.node.of_type;
            let is_single_required = of_type.lists == 0 && of_type.is_required();
            if operation == Operation::Mutation {
                if !is_single_required || of_type.name != names::EDFS_PUBLISH_RESULT {
                    findings.mutation_types.push((coordinates, self.type_text(of_type)));
                }
                continue;
            }
            let returns_entity = match self.out.concrete_types.get(of_type.name) {
                Some(types) => types.as_slice().iter().any(|name| self.out.keys.contains(*name)),
                None => self.out.keys.contains(of_type.name),
            };
            if !returns_entity || !is_single_required {
                findings.response_types.push((coordinates, self.type_text(of_type)));
            }
        }
    }

    /// Entities of an event-driven subgraph are stubs: external key fields and nothing else.
    fn check_entity(&self, definition: &TypeDef, key_fields: &SymSet, findings: &mut Findings) {
        if let Some(keys) = self.out.keys.get(definition.name) {
            let resolvable: Vec<Sym> =
                keys.iter().filter(|key| !key.is_unresolvable).map(|key| key.normalized).collect();
            if !resolvable.is_empty() {
                findings.resolvable_keys.push((definition.name, resolvable));
            }
        }
        for field in self.out.fields_of(definition) {
            let name = field.node.name;
            let finding = (self.coordinates(field.parent, name), self.text(name).to_string());
            if !key_fields.contains(name) {
                findings.non_key_fields.push(finding);
            } else if !field.is_external {
                findings.non_external_key_fields.push(finding);
            }
        }
    }

    fn is_publish_result_valid(&self) -> bool {
        let Some(definition) = self.type_named(names::EDFS_PUBLISH_RESULT) else {
            return true;
        };
        if definition.kind != Kind::Object {
            return false;
        }
        match self.out.fields_of(definition) {
            [field] => {
                field.node.name == names::SUCCESS
                    && field.node.arguments.is_empty()
                    && self.type_text(field.node.of_type) == "Boolean!"
            }
            _ => false,
        }
    }

    fn input_fields(&self, name: Sym) -> Option<&[Member]> {
        let definition = self.type_named(name)?;
        Some(if definition.kind == Kind::Input { self.ast.members_of(definition.children) } else { &[] })
    }

    fn is_stream_configuration_valid(&self) -> bool {
        let Some(fields) = self.input_fields(names::EDFS_NATS_STREAM_CONFIGURATION) else {
            return true;
        };
        fields.len() == 3
            && fields.iter().all(|field| {
                let of_type = self.type_text(field.of_type);
                match field.name {
                    names::CONSUMER_INACTIVE_THRESHOLD => {
                        let is_default = matches!(field.default, Value::Int(text) if self.text(text) == "30");
                        of_type == "Int!" && is_default
                    }
                    names::CONSUMER_NAME | names::STREAM_NAME => of_type == "String!",
                    _ => false,
                }
            })
    }

    fn are_delivery_guarantees_valid(&self) -> bool {
        match self.input_fields(names::COSMO_STREAMS_DELIVERY_GUARANTEES) {
            None => true,
            Some([field]) => {
                field.name == names::MODE
                    && self.type_text(field.of_type) == "cosmoStreams__DeliveryGuaranteeMode!"
                    && field.default == Value::Enum(names::OFF_UPPER)
            }
            Some(_) => false,
        }
    }

    fn is_delivery_guarantee_mode_valid(&self) -> bool {
        let Some(definition) = self.type_named(names::COSMO_STREAMS_DELIVERY_GUARANTEE_MODE) else {
            return true;
        };
        let values = self.ast.members_of(definition.children);
        let defines = |name: Sym| values.iter().any(|value| value.name == name);
        definition.kind == Kind::Enum
            && values.len() == 2
            && defines(names::OFF_UPPER)
            && defines(names::CURSOR_UPPER)
    }

    /// Leaves out a type that federation must not see.
    fn remove_type(&mut self, name: Sym) {
        if let Some(position) = self.types.get(name) {
            self.out.types[position].extension = Extension::Removed;
        }
    }
}

#[derive(Default)]
struct Findings {
    /// Coordinates and the directives that don't belong there.
    root_fields: Vec<(String, Vec<Sym>)>,
    response_types: Vec<(String, String)>,
    mutation_types: Vec<(String, String)>,
    resolvable_keys: Vec<(Sym, Vec<Sym>)>,
    non_external_key_fields: Vec<(String, String)>,
    non_key_fields: Vec<(String, String)>,
    non_entities: Vec<Sym>,
}
