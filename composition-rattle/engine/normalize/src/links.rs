//! `@link` and `@composeDirective`.
use messages::errors;
use messages::warnings;
use subgraph::collections::SymMap;
use subgraph::model::{CustomDirective, LinkImport};
use subgraph::text::{string_of, value_node_name};
use syntax::ast::{Description, Directive, Value};
use syntax::interner::Sym;
use syntax::names;

use crate::arguments::print_value;
use crate::state::Normalizer;

struct CoreFeature {
    url: String,
    major_version: i64,
    minor_version: i64,
}

/// The path of an absolute URL.
fn path_of(url: &str) -> Option<&str> {
    let url = url.trim_matches(|character: char| character <= ' ');
    let (scheme, rest) = url.split_once(':')?;
    let is_scheme = scheme.starts_with(|character: char| character.is_ascii_alphabetic())
        && scheme.bytes().all(|byte| byte.is_ascii_alphanumeric() || matches!(byte, b'+' | b'-' | b'.'));
    if !is_scheme {
        return None;
    }
    let rest = match rest.find(['?', '#']) {
        Some(end) => &rest[..end],
        None => rest,
    };
    let is_web = matches!(scheme.to_ascii_lowercase().as_str(), "http" | "https" | "ws" | "wss" | "ftp");
    let authority = match rest.strip_prefix("//") {
        Some(authority) => authority,
        None if is_web => rest.trim_start_matches('/'),
        None => return Some(rest),
    };
    let (host, path) = match authority.find('/') {
        Some(slash) => authority.split_at(slash),
        None => (authority, ""),
    };
    if is_web && host.is_empty() {
        return None;
    }
    // A web URL always has a path.
    Some(if is_web && path.is_empty() { "/" } else { path })
}

fn parse_version(version: &str) -> Option<(i64, i64)> {
    let (major, minor) = version.strip_prefix('v')?.split_once('.')?;
    let is_number = |text: &str| !text.is_empty() && text.bytes().all(|byte| byte.is_ascii_digit());
    if !is_number(major) || !is_number(minor) {
        return None;
    }
    Some((major.parse().unwrap_or(i64::MAX), minor.parse().unwrap_or(i64::MAX)))
}

fn parse_feature_url(url: &str) -> Result<CoreFeature, String> {
    let Some(path) = path_of(url) else {
        return Err(errors::invalid_link_directive_url_error(url));
    };
    let segments: Vec<&str> = path.split('/').collect();
    let version = segments[segments.len() - 1];
    if version.is_empty() {
        return Err(if segments.len() < 3 {
            errors::no_path_link_directive_url_error(url)
        } else {
            errors::no_version_link_directive_url_error(url)
        });
    }
    let Some((major_version, minor_version)) = parse_version(version) else {
        return Err(errors::invalid_version_link_directive_url_error(url, version));
    };
    if segments.len() < 3 || segments[segments.len() - 2].is_empty() {
        return Err(errors::no_feature_name_link_directive_url_error(url));
    }
    Ok(CoreFeature { url: url[..url.len() - version.len()].to_string(), major_version, minor_version })
}

impl Normalizer<'_> {
    /// Returns false if a `@link` is too broken to continue.
    pub fn read_links(&mut self) -> bool {
        let directives = self.schema.directives;
        let links = self.directives_named(directives, names::LINK).to_vec();
        let mut imports: SymMap<LinkImport> = SymMap::new();
        for link in links {
            if link.arguments.is_empty() {
                continue;
            }
            if let Err(found) = self.read_link(&link, &mut imports) {
                self.errors.extend(found);
                return false;
            }
        }
        self.out.imports = imports;
        for directive in self.directives_named(directives, names::COMPOSE_DIRECTIVE).to_vec() {
            let argument = self.ast.arguments_of(directive.arguments).first();
            if let Some(name) = argument.and_then(|argument| string_of(argument.value)) {
                self.compose_directive(name);
            }
        }
        // Only imports of composed directives matter to federation.
        let mut composed: SymMap<LinkImport> = SymMap::new();
        for (position, name) in self.out.imports.keys().iter().enumerate() {
            let directive = self.names.text(*name).get(1..).and_then(|name| self.names.find(name));
            if directive.is_some_and(|directive| self.out.federated_directives.contains(directive)) {
                composed.push(*name, *self.out.imports.value_at(position));
            }
        }
        self.out.imports = composed;
        true
    }

    fn read_link(&mut self, link: &Directive, imports: &mut SymMap<LinkImport>) -> Result<(), Vec<String>> {
        let mut feature: Option<CoreFeature> = None;
        // The imported name, and the name it has in this subgraph.
        let mut imported: Vec<(Sym, Sym)> = Vec::new();
        for argument in self.ast.arguments_of(link.arguments) {
            match argument.name {
                names::URL_LOWER => {
                    let url = string_of(argument.value).map_or("", |url| self.text(url));
                    feature = match parse_feature_url(url) {
                        Ok(feature) => Some(feature),
                        Err(error) => return Err(vec![error]),
                    };
                }
                names::IMPORT => match argument.value {
                    Value::String(name) | Value::Block(name) => imported.push((name, name)),
                    Value::List(items) => imported = self.read_imports(self.ast.items_of(items))?,
                    value => {
                        return Err(vec![errors::non_iterable_link_directive_import_error(value_node_name(value))]);
                    }
                },
                _ => {}
            }
        }
        let Some(feature) = feature else {
            return Err(vec![String::from(errors::NO_LINK_DIRECTIVE_URL_ERROR)]);
        };
        let core_url = self.names.intern(&feature.url);
        for (name, local_name) in imported {
            imports.insert(
                local_name,
                LinkImport {
                    name,
                    core_url,
                    major_version: feature.major_version,
                    minor_version: feature.minor_version,
                },
            );
        }
        Ok(())
    }

    fn read_imports(&self, items: &[Value]) -> Result<Vec<(Sym, Sym)>, Vec<String>> {
        let mut imported = Vec::new();
        let mut found: Vec<String> = Vec::new();
        for (position, item) in items.iter().enumerate() {
            match *item {
                Value::String(name) | Value::Block(name) => imported.push((name, name)),
                Value::Object(_) => match self.read_import(*item) {
                    Ok(import) => imported.push(import),
                    Err(errors) => found.extend(errors),
                },
                _ => found.push(errors::invalid_sub_value_link_directive_import_error(position as i64)),
            }
        }
        if found.is_empty() { Ok(imported) } else { Err(found) }
    }

    /// `{ name: "@directive", as: "@other" }`
    fn read_import(&self, value: Value) -> Result<(Sym, Sym), Vec<String>> {
        let Value::Object(fields) = value else {
            return Err(Vec::new());
        };
        let printed = print_value(self.ast, self.names, value);
        let mut found: Vec<String> = Vec::new();
        let mut name = names::EMPTY;
        let mut rename = names::EMPTY;
        for field in self.ast.arguments_of(fields) {
            let field_name = self.text(field.name);
            match (field.name, string_of(field.value)) {
                (names::AS, Some(text)) => rename = text,
                (names::NAME, Some(text)) => name = text,
                (names::AS | names::NAME, None) => {
                    found.push(errors::invalid_field_link_directive_import_object_error(field_name, &printed));
                }
                _ => found.push(errors::unknown_field_link_directive_import_object_error(field_name, &printed)),
            }
        }
        let is_directive = |name: Sym| self.text(name).starts_with('@');
        if name == names::EMPTY {
            found.push(errors::no_name_field_link_directive_import_object_error(&printed));
        } else if rename != names::EMPTY && is_directive(name) != is_directive(rename) {
            found.push(errors::invalid_link_directive_import_object_error(self.text(name), self.text(rename)));
        }
        if !found.is_empty() {
            return Err(found);
        }
        Ok((name, if rename == names::EMPTY { name } else { rename }))
    }

    /// `name` starts with an `@`.
    fn compose_directive(&mut self, name: Sym) {
        let text = self.names.text(name);
        let Some(directive_text) = text.strip_prefix('@') else {
            self.errors.push(errors::no_leading_at_compose_directive_name_error(text));
            return;
        };
        let directive = self.names.find(directive_text);
        let is_one_of = directive == Some(names::ONE_OF);
        if is_one_of {
            self.warn(warnings::composed_one_of_directive_warning());
        } else if directive.is_some_and(|directive| self.builtins.directive(directive).is_some()) {
            self.errors.push(errors::invalid_compose_directive_name_error(text));
            return;
        }
        let text = self.names.text(name);
        let position = match self.out.custom_directives.iter().position(|custom| Some(custom.name) == directive) {
            Some(position) => position,
            None if is_one_of => {
                let position = self.builtins.directive(names::ONE_OF).unwrap_or(0);
                let definition = self.ast.definitions[position as usize];
                self.out.custom_directives.push(CustomDirective {
                    name: names::ONE_OF,
                    description: Description::Absent,
                    arguments: definition.members,
                    locations: definition.names,
                    location_bits: subgraph::builtins::location_bits(self.ast.names_of(definition.names)),
                    is_repeatable: definition.is_repeatable,
                    is_composed: false,
                    is_referenced: false,
                    major_version: -1,
                    minor_version: -1,
                    definition: position,
                });
                self.out.custom_directives.len() - 1
            }
            None => {
                self.errors.push(errors::unknown_compose_directive_name_error(text));
                return;
            }
        };
        let Some(import) = self.out.imports.get(name).copied() else {
            self.errors.push(errors::unimported_compose_directive_name_error(text));
            return;
        };
        let custom = &mut self.out.custom_directives[position];
        custom.major_version = import.major_version;
        custom.minor_version = import.minor_version;
        custom.is_composed = true;
        let custom_name = custom.name;
        self.out.federated_directives.insert(custom_name, position as u32);
    }
}
