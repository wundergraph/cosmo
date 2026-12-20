//! The normalized form of one subgraph.
use syntax::ast::{Description, Kind, Member, Span, Type, Value};
use syntax::interner::Sym;
use syntax::names;

use crate::collections::{PairMap, SymMap, SymSet};
use scopes::AllOf;

#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum Operation {
    Mutation,
    Query,
    Subscription,
}

impl Operation {
    pub const ALL: [Operation; 3] = [Operation::Query, Operation::Mutation, Operation::Subscription];

    pub fn of_keyword(keyword: Sym) -> Operation {
        match keyword {
            names::MUTATION_KEYWORD => Operation::Mutation,
            names::SUBSCRIPTION_KEYWORD => Operation::Subscription,
            _ => Operation::Query,
        }
    }

    pub fn of_default_type(name: Sym) -> Option<Operation> {
        match name {
            names::DEFAULT_MUTATION => Some(Operation::Mutation),
            names::DEFAULT_QUERY => Some(Operation::Query),
            names::DEFAULT_SUBSCRIPTION => Some(Operation::Subscription),
            _ => None,
        }
    }

    pub fn keyword(self) -> Sym {
        match self {
            Operation::Mutation => names::MUTATION_KEYWORD,
            Operation::Query => names::QUERY_KEYWORD,
            Operation::Subscription => names::SUBSCRIPTION_KEYWORD,
        }
    }

    pub fn default_type(self) -> Sym {
        match self {
            Operation::Mutation => names::DEFAULT_MUTATION,
            Operation::Query => names::DEFAULT_QUERY,
            Operation::Subscription => names::DEFAULT_SUBSCRIPTION,
        }
    }
}

/// How a type was declared. `@extends` is a definition that extends, so it is neither of the first two.
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum Extension {
    None,
    Real,
    Extends,
    /// Only of use within the subgraph.
    Removed,
}

/// What `@openfed__configureDescription` asks for.
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub struct ConfiguredDescription {
    pub propagate: bool,
    /// Empty without a text.
    pub text: Sym,
}

/// In place of a position, where an `Option` would take twice the space.
pub const NONE: u32 = u32::MAX;

pub fn has(known: u64, directive: Sym) -> bool {
    known & directive.directive_bit() != 0
}

#[derive(Clone, Copy)]
pub struct TypeDef {
    pub name: Sym,
    /// The name in the federated graph, which differs for a root type with a custom name.
    pub federated_name: Sym,
    pub kind: Kind,
    pub extension: Extension,
    pub is_root: bool,
    pub description: Description,
    pub configured_description: Option<ConfiguredDescription>,
    /// Grouped by name.
    pub directives: Span,
    pub known: u64,
    /// Object and interface types: a range of `Subgraph::fields`. Enum and input types: of `Ast::members`.
    pub children: Span,
    /// A range of `Ast::names`: implemented interfaces, or the members of a union.
    pub names: Span,
}

/// A field's `Member` without the default value, which only inputs have.
#[derive(Clone, Copy)]
pub struct FieldNode {
    pub description: Description,
    pub name: Sym,
    pub of_type: Type,
    pub arguments: Span,
    pub directives: Span,
    pub known: u64,
}

impl FieldNode {
    pub fn new(member: &Member) -> FieldNode {
        let Member { description, name, of_type, arguments, directives, known, .. } = *member;
        FieldNode { description, name, of_type, arguments, directives, known }
    }

    pub fn member(&self) -> Member {
        let FieldNode { description, name, of_type, arguments, directives, known } = *self;
        Member { description, name, of_type, default: Value::Absent, arguments, directives, known }
    }
}

#[derive(Clone, Copy)]
pub struct Field {
    /// Its directives are grouped by name and include those inherited from the type.
    pub node: FieldNode,
    pub parent: Sym,
    pub federated_parent: Sym,
    /// Declared `@external`.
    pub is_external: bool,
    /// The subgraph can always resolve the field, whatever its declaration says.
    pub is_provided: bool,
    pub is_shareable: bool,
    /// `@external`, and nothing seen so far justifies that.
    pub is_unjustified: bool,
    /// A position in `Subgraph::conditions` if a `@provides` or `@requires` makes the field conditional, or `NONE`.
    pub conditions: u32,
    /// Another subgraph has taken the field over.
    pub is_overridden: bool,
    /// Can't be selected from its own type because a key needs it from elsewhere.
    pub is_external_key: bool,
    /// The levels of `@semanticNonNull` as bits.
    pub null_levels: Option<u32>,
    /// A position in `Subgraph::cache_tags`, or `NONE`.
    pub cache_tags: u32,
}

pub struct Key {
    pub raw: Sym,
    pub normalized: Sym,
    /// A range of `Ast::selections`, sorted by name.
    pub selections: Span,
    pub is_unresolvable: bool,
    pub is_valid: bool,
    /// Contains an `@external` field this subgraph can't provide.
    pub is_external: bool,
}

#[derive(Default)]
pub struct EntityInterface {
    pub concrete_types: SymSet,
    /// Name and named type of each field.
    pub fields: Vec<(Sym, Sym)>,
    pub interface_fields: SymSet,
    pub interface_object_fields: SymSet,
    pub is_interface_object: bool,
    pub is_resolvable: bool,
}

#[derive(Clone, Default)]
pub struct Requirement {
    pub requires_authentication: bool,
    pub scopes: Vec<AllOf>,
}

#[derive(Default)]
pub struct Authorization {
    pub requirement: Requirement,
    pub fields: SymMap<Requirement>,
}

/// A path to a field that only a `@provides` makes available.
#[derive(Clone, PartialEq, Eq, Debug)]
pub struct Condition {
    pub coordinates: Vec<String>,
    pub fields: Vec<Sym>,
}

/// The field sets that make one field conditional.
#[derive(Default)]
pub struct FieldConditions {
    pub provided_by: Vec<Condition>,
    pub is_required: bool,
}

#[derive(Clone, PartialEq, Eq, Debug)]
pub struct FieldSetUse {
    /// Empty for a key.
    pub field: Sym,
    pub selection_set: Sym,
    pub disable_entity_resolver: bool,
    pub conditions: Vec<Condition>,
}

#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum Provider {
    Kafka,
    Nats,
    Redis,
}

#[derive(Clone, Copy, PartialEq, Debug)]
pub struct StreamConfiguration {
    pub consumer_inactive_threshold: f64,
    pub consumer_name: Sym,
    pub stream_name: Sym,
}

#[derive(Clone, PartialEq, Debug)]
pub struct Event {
    pub field: Sym,
    pub provider: Provider,
    pub provider_id: Sym,
    /// `publish`, `request` or `subscribe`.
    pub action: Sym,
    /// Topics, subjects or channels.
    pub targets: Vec<Sym>,
    pub stream: Option<StreamConfiguration>,
    /// `deliveryGuarantees: { mode: CURSOR }`.
    pub has_cursor: bool,
}

#[derive(Clone, Copy, PartialEq, Debug)]
pub struct EntityCache {
    pub type_name: Sym,
    pub max_age: f64,
    pub not_found_ttl: f64,
    pub include_headers: bool,
    pub partial_load: bool,
    pub shadow_mode: bool,
}

#[derive(Clone, Copy, PartialEq, Debug)]
pub struct CacheWrite {
    pub entity: Sym,
    pub field: Sym,
    pub operation: Operation,
    /// Unused when the field invalidates.
    pub max_age: f64,
}

#[derive(Default, Clone)]
pub struct EntityCaching {
    pub invalidations: Vec<CacheWrite>,
    pub populations: Vec<CacheWrite>,
    /// Field and format.
    pub tags: Vec<(Sym, Sym)>,
    pub entities: Vec<EntityCache>,
}

#[derive(Default)]
pub struct CacheTags {
    pub formats: SymSet,
    /// The arguments the formats refer to, as dotted paths.
    pub references: SymSet,
}

/// What the router needs to know about one type of a subgraph.
pub struct Configuration {
    pub type_name: Sym,
    pub is_root: bool,
    pub fields: Vec<Sym>,
    pub external_fields: Vec<Sym>,
    pub keys: Vec<FieldSetUse>,
    /// Behind a pointer because most types have none of it.
    pub details: Option<Box<ConfigurationDetails>>,
}

#[derive(Default)]
pub struct ConfigurationDetails {
    pub is_interface_object: Option<bool>,
    pub concrete_types: Vec<Sym>,
    pub events: Vec<Event>,
    pub provides: Vec<FieldSetUse>,
    pub requires: Vec<FieldSetUse>,
    pub fetch_reasons: Vec<Sym>,
    pub caching: Option<EntityCaching>,
}

impl Configuration {
    pub fn new(type_name: Sym, is_root: bool) -> Configuration {
        Configuration {
            type_name,
            is_root,
            fields: Vec::new(),
            external_fields: Vec::new(),
            keys: Vec::new(),
            details: None,
        }
    }

    pub fn details_mut(&mut self) -> &mut ConfigurationDetails {
        self.details.get_or_insert_with(Box::default)
    }
}

pub struct FieldWeight {
    pub type_name: Sym,
    pub field: Sym,
    pub weight: Option<f64>,
    pub arguments: SymMap<f64>,
    /// By `directive.argument`.
    pub directive_arguments: SymMap<f64>,
}

pub struct ListSize {
    pub type_name: Sym,
    pub field: Sym,
    pub assumed_size: Option<f64>,
    pub slicing_arguments: Vec<Sym>,
    pub sized_fields: Vec<Sym>,
    pub require_one_slicing_argument: bool,
}

/// `@cost` and `@listSize`.
#[derive(Default)]
pub struct Costs {
    pub fields: Vec<FieldWeight>,
    pub field_positions: PairMap,
    pub list_sizes: Vec<ListSize>,
    pub types: SymMap<f64>,
    /// By `directive.argument`.
    pub directive_arguments: SymMap<f64>,
}

impl Costs {
    pub fn field(&mut self, type_name: Sym, field: Sym) -> &mut FieldWeight {
        let position = match self.field_positions.get(type_name.0, field.0) {
            Some(position) => position as usize,
            None => {
                self.field_positions.insert(type_name.0, field.0, self.fields.len() as u32);
                self.fields.push(FieldWeight {
                    type_name,
                    field,
                    weight: None,
                    arguments: SymMap::new(),
                    directive_arguments: SymMap::new(),
                });
                self.fields.len() - 1
            }
        };
        &mut self.fields[position]
    }

    /// A field has one `@listSize`. A later one replaces it.
    pub fn set_list_size(&mut self, size: ListSize) {
        for existing in self.list_sizes.iter_mut() {
            if existing.type_name == size.type_name && existing.field == size.field {
                *existing = size;
                return;
            }
        }
        self.list_sizes.push(size);
    }
}

/// The definition of a directive that is not built in.
#[derive(Clone, Copy)]
pub struct CustomDirective {
    pub name: Sym,
    pub description: Description,
    /// A range of `Ast::members`, without duplicates.
    pub arguments: Span,
    /// A range of `Ast::names`, without duplicates.
    pub locations: Span,
    pub location_bits: u32,
    pub is_repeatable: bool,
    /// Named by `@composeDirective`.
    pub is_composed: bool,
    pub is_referenced: bool,
    pub major_version: i64,
    pub minor_version: i64,
    /// The position in `Ast::definitions`.
    pub definition: u32,
}

/// What `@link(import:)` says about one name.
#[derive(Clone, Copy, PartialEq, Debug)]
pub struct LinkImport {
    pub name: Sym,
    pub core_url: Sym,
    pub major_version: i64,
    pub minor_version: i64,
}

#[derive(Clone, PartialEq, Eq, Debug)]
pub struct Warning {
    pub message: String,
    /// Empty for a warning about the whole graph.
    pub subgraph: Sym,
}

pub struct Subgraph {
    pub name: Sym,
    pub types: Vec<TypeDef>,
    pub fields: Vec<Field>,
    pub conditions: Vec<FieldConditions>,
    /// The object types that implement an interface or belong to a union.
    pub concrete_types: SymMap<SymSet>,
    /// The interfaces that implement an interface.
    pub implementing_interfaces: SymMap<SymSet>,
    pub keys: SymMap<Vec<Key>>,
    pub entity_interfaces: SymMap<EntityInterface>,
    /// Root types by the name they have in this subgraph.
    pub operations: SymMap<Operation>,
    pub authorization: SymMap<Authorization>,
    /// By the subgraph that is overridden, then by type: the fields this subgraph takes over.
    pub overrides: SymMap<SymMap<SymSet>>,
    /// By the federated name of the type.
    pub configurations: SymMap<Configuration>,
    pub costs: Costs,
    pub cache_tags: Vec<CacheTags>,
    pub custom_directives: Vec<CustomDirective>,
    /// Positions in `custom_directives` of those that may reach the federated graph, by name.
    pub federated_directives: SymMap<u32>,
    /// By `@name`, only for composed directives.
    pub imports: SymMap<LinkImport>,
    /// Names of the directive definitions in the normalized schema.
    pub directive_names: SymSet,
    pub is_version_two: bool,
    pub is_event_driven: bool,
    /// The normalized schema, as a range of the text that all subgraphs share.
    pub sdl: Span,
    /// The schema definition or extension alone. Empty without one.
    pub schema_sdl: String,
}

impl Subgraph {
    pub fn new(name: Sym) -> Subgraph {
        Subgraph {
            name,
            types: Vec::new(),
            fields: Vec::new(),
            conditions: Vec::new(),
            concrete_types: SymMap::new(),
            implementing_interfaces: SymMap::new(),
            keys: SymMap::new(),
            entity_interfaces: SymMap::new(),
            operations: SymMap::new(),
            authorization: SymMap::new(),
            overrides: SymMap::new(),
            configurations: SymMap::new(),
            costs: Costs::default(),
            cache_tags: Vec::new(),
            custom_directives: Vec::new(),
            federated_directives: SymMap::new(),
            imports: SymMap::new(),
            directive_names: SymSet::new(),
            is_version_two: false,
            is_event_driven: false,
            sdl: Span::EMPTY,
            schema_sdl: String::new(),
        }
    }

    pub fn fields_of(&self, definition: &TypeDef) -> &[Field] {
        &self.fields[definition.children.indices()]
    }

    /// The operation a type is the root of, also by its default name.
    pub fn operation_of(&self, type_name: Sym) -> Option<Operation> {
        match self.operations.get(type_name) {
            Some(operation) => Some(*operation),
            None => Operation::of_default_type(type_name),
        }
    }

    pub fn federated_type_name(&self, type_name: Sym) -> Sym {
        match self.operations.get(type_name) {
            Some(operation) => operation.default_type(),
            None => type_name,
        }
    }

    /// Added with default values if the type has none yet.
    pub fn configuration(&mut self, type_name: Sym, is_root: bool) -> &mut Configuration {
        let position = match self.configurations.position(type_name) {
            Some(position) => position,
            None => self.configurations.push(type_name, Configuration::new(type_name, is_root)),
        };
        self.configurations.value_at_mut(position)
    }
}

/// Maps the types of the subgraph at hand, by name, to their positions. Reused for every subgraph.
#[derive(Default)]
pub struct TypeIndex {
    /// By symbol: a position plus one.
    slots: Vec<u32>,
}

impl TypeIndex {
    pub fn set(&mut self, name: Sym, position: usize) {
        if name.index() >= self.slots.len() {
            self.slots.resize((name.index() + 1).max(self.slots.len() * 2), 0);
        }
        self.slots[name.index()] = position as u32 + 1;
    }

    pub fn get(&self, name: Sym) -> Option<usize> {
        match self.slots.get(name.index()) {
            Some(slot) if *slot != 0 => Some(*slot as usize - 1),
            _ => None,
        }
    }

    pub fn unset(&mut self, name: Sym) {
        self.slots[name.index()] = 0;
    }

    pub fn clear(&mut self, types: &[TypeDef]) {
        for definition in types {
            self.slots[definition.name.index()] = 0;
        }
    }
}

/// Too many wrappers, so composition rejects the type.
pub fn is_too_deep(of_type: Type) -> bool {
    of_type.too_deep || of_type.lists as u32 + of_type.required.count_ones() >= 30
}

pub fn is_absent(value: Value) -> bool {
    value == Value::Absent
}
