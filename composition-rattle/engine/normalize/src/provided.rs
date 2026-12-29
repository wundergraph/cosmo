//! `@provides` and `@requires`: which fields are conditional, and what the router has to fetch first.
use messages::composite;
use messages::errors;
use messages::warnings;
use subgraph::model::{Condition, FieldConditions, FieldSetUse, NONE, TypeDef};
use subgraph::text::{is_base_scalar, kind_name};
use syntax::ast::{Kind, Selection, SelectionKind, Span};
use syntax::interner::Sym;
use syntax::names;

use crate::state::Normalizer;

struct Walk<'a, 'b> {
    normalizer: &'a mut Normalizer<'b>,
    is_provides: bool,
    directive: &'static str,
    directive_coordinates: String,
    field_set: Sym,
    root: Sym,
    /// Coordinates of the fields down to the current one. Starts with the field of a `@provides`.
    coordinates: Vec<String>,
    fields: Vec<Sym>,
    /// How many of the enclosing fields are external.
    external_ancestors: usize,
    has_conditional_field: bool,
}

/// What is wrong with the field set. Only the first finding is reported.
type Checked<T> = Result<T, String>;

fn is_abstract(kind: Kind) -> bool {
    kind == Kind::Interface || kind == Kind::Union
}

impl Normalizer<'_> {
    pub fn configure_conditional_field_sets(&mut self) {
        let conditional = core::mem::take(&mut self.conditional);
        for (position, type_name) in conditional.keys().iter().enumerate() {
            let sets = conditional.value_at(position);
            let Some(definition) = self.composite_named(*type_name) else {
                let error = errors::undefined_composite_output_type_error(self.text(*type_name));
                self.errors.push(error);
                continue;
            };
            self.out.configuration(definition.federated_name, false);
            let provides = self.check_conditional_field_sets(&definition, &sets.provides, true);
            let requires = self.check_conditional_field_sets(&definition, &sets.requires, false);
            let details = self.out.configuration(definition.federated_name, false).details_mut();
            details.provides = provides;
            details.requires = requires;
        }
    }

    fn check_conditional_field_sets(
        &mut self,
        definition: &TypeDef,
        sets: &[(Sym, Sym)],
        is_provides: bool,
    ) -> Vec<FieldSetUse> {
        let mut messages: Vec<String> = Vec::new();
        let mut uses = Vec::new();
        for (field, field_set) in sets {
            let parent = if is_provides {
                match self.provided_type(definition, *field, *field_set) {
                    Ok(parent) => parent,
                    Err(message) => {
                        messages.push(message);
                        continue;
                    }
                }
            } else {
                *definition
            };
            match self.check_field_set(definition, parent, *field, *field_set, is_provides) {
                Ok(Some(normalized)) => {
                    uses.push(FieldSetUse { field: *field, selection_set: normalized, disable_entity_resolver: false, conditions: Vec::new() });
                }
                Ok(None) => {}
                Err(message) => {
                    let coordinates = self.coordinates(definition.federated_name, *field);
                    messages.push([" On field \"", &coordinates, "\":\n -", &message].concat());
                }
            }
        }
        if messages.is_empty() {
            return uses;
        }
        let messages: Vec<&str> = messages.iter().map(|message| message.as_str()).collect();
        let directive = if is_provides { "provides" } else { "requires" };
        self.errors.push(errors::invalid_provides_or_requires_directives_error(directive, &messages));
        Vec::new()
    }

    /// The type a `@provides` selects from.
    fn provided_type(&mut self, definition: &TypeDef, field: Sym, field_set: Sym) -> Checked<TypeDef> {
        let Some(declared) = self.field(definition.name, field) else {
            panic!("a collected field is missing");
        };
        let named_type = declared.node.of_type.name;
        let coordinates = self.coordinates(definition.federated_name, field);
        if !is_base_scalar(named_type) {
            let Some(named) = self.type_named(named_type) else {
                return Err(errors::unknown_named_type_error_message(&coordinates, self.text(named_type)));
            };
            let named = *named;
            if matches!(named.kind, Kind::Object | Kind::Interface | Kind::Union) {
                if named.kind == Kind::Union {
                    let warning = warnings::provides_on_union_warning(
                        &coordinates,
                        self.text(field_set),
                        self.text(named_type),
                    );
                    self.warn(warning);
                }
                return Ok(named);
            }
        }
        Err(errors::incompatible_type_with_provides_error(&coordinates, self.text(named_type), self.subgraph_text()))
    }

    /// Returns the normalized field set if it makes anything conditional.
    fn check_field_set(
        &mut self,
        definition: &TypeDef,
        parent: TypeDef,
        field: Sym,
        field_set: Sym,
        is_provides: bool,
    ) -> Checked<Option<Sym>> {
        let parsed = match self.field_sets.parse(field_set, self.names, self.ast) {
            Ok(parsed) => parsed,
            Err(error) => return Err(errors::unparsable_field_set_error_message(self.text(field_set), &error)),
        };
        let directive_coordinates = self.coordinates(definition.federated_name, field);
        let coordinates = if is_provides { vec![directive_coordinates.clone()] } else { Vec::new() };
        let mut walk = Walk {
            normalizer: self,
            is_provides,
            directive: if is_provides { "provides" } else { "requires" },
            directive_coordinates,
            field_set,
            root: parent.name,
            coordinates,
            fields: vec![field],
            external_ancestors: 0,
            has_conditional_field: false,
        };
        walk.selections(&parent, parsed.written)?;
        Ok(if walk.has_conditional_field { Some(parsed.normalized) } else { None })
    }
}

impl Walk<'_, '_> {
    fn text(&self, name: Sym) -> &str {
        self.normalizer.text(name)
    }

    fn selections(&mut self, parent: &TypeDef, selections: Span) -> Checked<()> {
        let mut seen: Vec<Sym> = Vec::new();
        // The type of the previous field, if that field lacks the selection set it needs.
        let mut unselected: Option<TypeDef> = None;
        for position in selections.indices() {
            let selection = self.normalizer.ast.selections[position];
            match selection.kind {
                SelectionKind::FragmentSpread => {}
                SelectionKind::InlineFragment => {
                    if unselected.is_some() {
                        return Err(self.missing_selection_set(parent));
                    }
                    let condition = self.type_condition(parent, selection.name)?;
                    self.selections(&condition, selection.selections)?;
                }
                SelectionKind::Field => {
                    if parent.kind == Kind::Union {
                        return Err(errors::invalid_selection_on_union_error_message(
                            self.text(self.field_set),
                            &self.coordinates,
                            self.text(parent.name),
                        ));
                    }
                    self.mark_justified(parent.name, selection.name);
                    if unselected.is_some() {
                        return Err(self.missing_selection_set(parent));
                    }
                    unselected = self.field(parent, &selection, &mut seen)?;
                }
            }
        }
        match unselected {
            Some(named) => Err(self.missing_selection_set(&named)),
            None => Ok(()),
        }
    }

    fn missing_selection_set(&self, definition: &TypeDef) -> String {
        errors::invalid_selection_set_error_message(
            self.text(self.field_set),
            &self.coordinates,
            self.text(definition.name),
            kind_name(definition.kind),
        )
    }

    /// An `@external` field that a field set refers to has a reason to be there.
    fn mark_justified(&mut self, parent: Sym, name: Sym) {
        if let Some(position) = self.normalizer.find_field(parent, name) {
            self.normalizer.out.fields[position].is_unjustified = false;
        }
    }

    /// Returns the type of the field if it needs a selection set but has none.
    fn field(&mut self, parent: &TypeDef, selection: &Selection, seen: &mut Vec<Sym>) -> Checked<Option<TypeDef>> {
        let name = selection.name;
        let coordinates = self.normalizer.coordinates(parent.name, name);
        self.coordinates.push(coordinates.clone());
        self.fields.push(name);
        if name == names::TYPENAME {
            self.typename(parent, &coordinates)?;
            if !selection.selections.is_empty() {
                return Err(self.unexpected_selection_set(names::STRING_SCALAR, Kind::Scalar));
            }
            self.leave();
            return Ok(None);
        }
        let Some(position) = self.normalizer.find_field(parent.name, name) else {
            return Err(errors::undefined_field_in_field_set_error_message(
                self.text(self.field_set),
                self.text(parent.name),
                self.text(name),
            ));
        };
        if seen.contains(&name) {
            return Err(errors::duplicate_field_in_field_set_error_message(self.text(self.field_set), &coordinates));
        }
        seen.push(name);
        let declared = self.normalizer.out.fields[position];
        if !declared.is_provided {
            self.has_conditional_field = true;
        }
        let type_name = declared.node.of_type.name;
        let named = self.normalizer.type_named(type_name).copied();
        let is_leaf = is_base_scalar(type_name)
            || matches!(named, Some(TypeDef { kind: Kind::Scalar | Kind::Enum, .. }));
        if is_leaf {
            self.leaf(parent, position, &coordinates)?;
            if !selection.selections.is_empty() {
                let kind = named.map_or(Kind::Scalar, |named| named.kind);
                return Err(self.unexpected_selection_set(type_name, kind));
            }
            self.leave();
            return Ok(None);
        }
        let Some(named) = named else {
            return Err(errors::unknown_type_in_field_set_error_message(
                self.text(self.field_set),
                &coordinates,
                self.text(type_name),
            ));
        };
        let ancestors = self.external_ancestors;
        if declared.is_external {
            if self.is_provides {
                self.add_condition(position);
            }
            self.external_ancestors += 1;
        }
        if !matches!(named.kind, Kind::Object | Kind::Interface | Kind::Union) {
            if !selection.selections.is_empty() {
                return Err(self.unexpected_selection_set(type_name, named.kind));
            }
            self.external_ancestors = ancestors;
            self.leave();
            return Ok(None);
        }
        if parent.kind == Kind::Interface {
            if self.is_provides {
                self.warn_about_interface_field(&coordinates);
            }
            if self.mark_implementations(parent.name, name) && self.external_ancestors == 0 {
                self.has_conditional_field = true;
                self.external_ancestors += 1;
            }
        }
        if !selection.selections.is_empty() {
            self.selections(&named, selection.selections)?;
        }
        self.external_ancestors = ancestors;
        self.leave();
        Ok(if selection.selections.is_empty() { Some(named) } else { None })
    }

    fn leave(&mut self) {
        self.coordinates.pop();
        self.fields.pop();
    }

    fn unexpected_selection_set(&self, type_name: Sym, kind: Kind) -> String {
        errors::invalid_selection_set_definition_error_message(
            self.text(self.field_set),
            &self.coordinates,
            self.text(type_name),
            kind_name(kind),
        )
    }

    fn typename(&mut self, parent: &TypeDef, coordinates: &str) -> Checked<()> {
        if self.is_provides {
            return Err(errors::type_name_already_provided_error_message(
                coordinates,
                self.normalizer.subgraph_text(),
            ));
        }
        if self.external_ancestors == 0 {
            self.report_non_external(parent, coordinates);
        }
        Ok(())
    }

    /// A field without a selection set of its own.
    fn leaf(&mut self, parent: &TypeDef, position: usize, coordinates: &str) -> Checked<()> {
        let declared = self.normalizer.out.fields[position];
        let is_interface = parent.kind == Kind::Interface;
        if is_interface && self.is_provides {
            self.warn_about_interface_field(coordinates);
        }
        if self.external_ancestors == 0 && !declared.is_external {
            self.report_non_external(parent, coordinates);
            return Ok(());
        }
        if is_interface {
            self.mark_implementations(parent.name, declared.node.name);
        }
        if self.external_ancestors == 0 && declared.is_provided {
            let subgraph = self.normalizer.subgraph_text();
            if self.normalizer.out.is_version_two {
                return Err(errors::field_already_provided_error_message(coordinates, subgraph, self.directive));
            }
            let warning = warnings::field_already_provided_warning(
                coordinates,
                self.directive,
                &self.directive_coordinates,
                subgraph,
            );
            self.normalizer.warn(warning);
            return Ok(());
        }
        let is_conditional = declared.is_external && !declared.is_provided;
        if is_conditional || self.is_provides {
            self.add_condition(position);
        }
        Ok(())
    }

    /// The field set at hand makes a field conditional.
    fn add_condition(&mut self, position: usize) {
        let out = &mut self.normalizer.out;
        let conditions = match out.fields[position].conditions {
            NONE => {
                out.fields[position].conditions = out.conditions.len() as u32;
                out.conditions.push(FieldConditions::default());
                out.conditions.len() - 1
            }
            conditions => conditions as usize,
        };
        if self.is_provides {
            let condition = Condition { coordinates: self.coordinates.clone(), fields: self.fields.clone() };
            out.conditions[conditions].provided_by.push(condition);
        } else {
            out.conditions[conditions].is_required = true;
        }
    }

    fn selection_text(&self) -> String {
        let count = self.fields.len();
        [self.text(self.fields[count - 2]), " { ", self.text(self.fields[count - 1]), " }"].concat()
    }

    fn warn_about_interface_field(&mut self, coordinates: &str) {
        let warning = warnings::provides_with_interface_field_selection_warning(
            &self.directive_coordinates,
            coordinates,
            self.text(self.field_set),
            &self.selection_text(),
        );
        self.normalizer.warn(warning);
    }

    /// The field does not depend on anything outside of the subgraph, so it has no place in the field set.
    fn report_non_external(&mut self, parent: &TypeDef, coordinates: &str) {
        let subgraph = self.normalizer.subgraph_text();
        let field_set = self.text(self.field_set);
        if parent.kind == Kind::Interface {
            let error = errors::directly_provided_interface_field_error(
                &self.directive_coordinates,
                self.directive,
                field_set,
                &self.selection_text(),
                subgraph,
                coordinates,
            );
            self.normalizer.errors.push(error);
            return;
        }
        if self.normalizer.out.is_version_two {
            let error = composite::non_external_conditional_field_error(
                &self.directive_coordinates,
                self.directive,
                field_set,
                subgraph,
                coordinates,
            );
            self.normalizer.errors.push(error);
            return;
        }
        let warning = warnings::non_external_conditional_field_warning(
            &self.directive_coordinates,
            subgraph,
            coordinates,
            field_set,
            self.directive,
        );
        self.normalizer.warn(warning);
    }

    /// Whether an object behind an interface can't resolve the field on its own.
    fn mark_implementations(&mut self, interface: Sym, field: Sym) -> bool {
        let Some(types) = self.normalizer.out.concrete_types.get(interface) else {
            return false;
        };
        let types = types.as_slice().to_vec();
        let mut has_external_field = false;
        for type_name in types {
            let is_object = self.normalizer.type_named(type_name).is_some_and(|named| named.kind == Kind::Object);
            if !is_object {
                continue;
            }
            let Some(position) = self.normalizer.find_field(type_name, field) else {
                continue;
            };
            if self.normalizer.out.fields[position].is_provided {
                continue;
            }
            if !self.is_provides {
                return true;
            }
            self.add_condition(position);
            has_external_field = true;
        }
        has_external_field
    }

    /// The type an inline fragment narrows to.
    fn type_condition(&mut self, parent: &TypeDef, condition: Sym) -> Checked<TypeDef> {
        let field_set = self.text(self.field_set);
        if condition == names::EMPTY {
            let location = match self.coordinates.last() {
                Some(coordinates) => coordinates.as_str(),
                None => self.text(self.root),
            };
            return Err(errors::inline_fragment_without_type_condition_error_message(field_set, location));
        }
        if condition == parent.name {
            return Ok(*parent);
        }
        let Some(named) = self.normalizer.type_named(condition) else {
            return Err(errors::unknown_inline_fragment_type_condition_error_message(
                field_set,
                &self.coordinates,
                self.text(parent.name),
                self.text(condition),
            ));
        };
        let concrete = &self.normalizer.out.concrete_types;
        let is_possible = match named.kind {
            Kind::Interface | Kind::Union if is_abstract(parent.kind) => {
                match (concrete.get(condition), concrete.get(parent.name)) {
                    (Some(condition_types), Some(parent_types)) => !parent_types.is_disjoint(condition_types),
                    _ => false,
                }
            }
            Kind::Interface => self.normalizer.ast.names_of(parent.names).contains(&condition),
            Kind::Union => concrete.get(condition).is_some_and(|types| types.contains(parent.name)),
            Kind::Object if !is_abstract(parent.kind) => {
                return Err(errors::invalid_inline_fragment_type_error_message(
                    field_set,
                    &self.coordinates,
                    self.text(condition),
                    self.text(parent.name),
                ));
            }
            Kind::Object => concrete.get(parent.name).is_some_and(|types| types.contains(condition)),
            _ => {
                return Err(errors::invalid_inline_fragment_type_condition_type_error_message(
                    field_set,
                    &self.coordinates,
                    self.text(parent.name),
                    self.text(condition),
                    kind_name(named.kind),
                ));
            }
        };
        if is_possible {
            return Ok(*named);
        }
        Err(composite::invalid_inline_fragment_type_condition_error_message(
            field_set,
            &self.coordinates,
            self.text(condition),
            kind_name(parent.kind),
            self.text(parent.name),
            kind_name(named.kind),
        ))
    }
}
