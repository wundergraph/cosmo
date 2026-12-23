//! Why a field can't be resolved.
const QUOTATION_JOIN: &str = "\", \"";
/// Longer paths lose their middle.
const MAX_PATH_ENDS: usize = 5;

#[derive(Clone, PartialEq, Eq, Debug)]
pub enum Step {
    Field(String),
    /// The type condition of an inline fragment.
    Fragment(String),
}

pub struct UnresolvableField<'a> {
    pub type_name: &'a str,
    pub name: &'a str,
    pub resolving: Vec<&'a str>,
    /// Subgraphs that define the field `@external` and were within reach.
    pub external: Vec<&'a str>,
}

/// The first entity above the field.
pub struct Ancestor<'a> {
    pub type_name: &'a str,
    /// The subgraphs that return it.
    pub subgraphs: Vec<&'a str>,
    /// Per subgraph that can be entered, its keys, and which of `subgraphs` satisfy them.
    pub targets: Vec<(&'a str, Vec<(&'a str, Vec<&'a str>)>)>,
}

impl UnresolvableField<'_> {
    pub fn coordinates(&self) -> String {
        [self.type_name, ".", self.name].concat()
    }

    fn is_in(&self, subgraph: &str) -> bool {
        self.resolving.contains(&subgraph) || self.external.contains(&subgraph)
    }
}

fn plural(count: usize) -> &'static str {
    if count > 1 { "s" } else { "" }
}

pub fn selection_set(path: &[Step], field: &str, is_leaf: bool) -> String {
    let truncated = path.len().saturating_sub(MAX_PATH_ENDS * 2);
    let is_truncated = truncated > 1;
    let mut shown: Vec<&Step> = path.iter().collect();
    if is_truncated {
        shown.drain(MAX_PATH_ENDS + 1..MAX_PATH_ENDS + truncated);
    }
    let mut output = String::new();
    for (index, step) in shown.iter().enumerate() {
        let indent = " ".repeat(index + 1);
        if is_truncated && index == MAX_PATH_ENDS + 1 {
            output.push_str(&[&indent, "... # and ", &truncated.to_string(), " truncated selections\n"].concat());
        }
        let (prefix, name) = match step {
            Step::Field(name) => ("", name),
            Step::Fragment(name) => ("... on ", name),
        };
        output.push_str(&[&indent, prefix, name, " {\n"].concat());
    }
    let depth = shown.len();
    output.push_str(&" ".repeat(depth + 1));
    output.push_str(field);
    if is_leaf {
        output.push_str(" <--\n");
    } else {
        output.push_str(&[" { <--\n", &" ".repeat(depth + 3), "...\n", &" ".repeat(depth + 2), "}\n"].concat());
    }
    for index in (0..depth).rev() {
        output.push_str(&" ".repeat(index + 1));
        output.push_str("}\n");
    }
    output
}

fn definition_reasons(root_coordinates: &str, root_subgraphs: &[&str], field: &UnresolvableField) -> Vec<String> {
    let coordinates = field.coordinates();
    let mut reasons = vec![
        [
            "The root type field \"", root_coordinates, "\" is defined in the following subgraph",
            plural(root_subgraphs.len()), ": \"", &root_subgraphs.join(QUOTATION_JOIN), "\".",
        ]
        .concat(),
    ];
    let resolving = [plural(field.resolving.len()), ": \"", &field.resolving.join(QUOTATION_JOIN), "\"."].concat();
    if field.external.is_empty() {
        reasons.push(["The field \"", &coordinates, "\" is defined in the following subgraph", &resolving].concat());
        return reasons;
    }
    reasons.push(
        ["The field \"", &coordinates, "\" is defined (and resolvable) in the following subgraph", &resolving].concat(),
    );
    reasons.push(
        [
            "The field \"", &coordinates, "\" is defined \"@external\" (and unresolvable) in the following subgraph",
            plural(field.external.len()), ": \"", &field.external.join(QUOTATION_JOIN), "\".",
        ]
        .concat(),
    );
    reasons
}

fn no_target_entities(type_name: &str) -> String {
    [
        "The type \"", type_name,
        "\" has no accessible target entities (resolvable @key directives) in any other subgraph, so accessing other subgraphs is not possible.",
    ]
    .concat()
}

fn no_other_ancestors(field: &UnresolvableField) -> String {
    [
        "The type \"", field.type_name,
        "\" is not a descendant of any other entity ancestors that can provide a shared route to access \"", field.name, "\".",
    ]
    .concat()
}

/// `from` is the subgraph that can't reach the field.
pub fn reasons(
    root_coordinates: &str,
    root_subgraphs: &[&str],
    field: &UnresolvableField,
    ancestor: Option<&Ancestor>,
    from: &str,
) -> Vec<String> {
    let mut reasons = definition_reasons(root_coordinates, root_subgraphs, field);
    let Some(ancestor) = ancestor else {
        if root_subgraphs.len() > 1 {
            reasons.push(
                [
                    "None of the subgraphs that shares the same root type field \"", root_coordinates,
                    "\" can provide a route to access \"", field.name, "\".",
                ]
                .concat(),
            );
        }
        reasons.push(
            [
                "The type \"", field.type_name,
                "\" is not a descendant of an entity ancestor that can provide a shared route to access \"", field.name, "\".",
            ]
            .concat(),
        );
        reasons.push(no_target_entities(field.type_name));
        return reasons;
    };
    let mut has_target = false;
    for (target, keys) in &ancestor.targets {
        if !field.is_in(target) {
            continue;
        }
        has_target = true;
        if *target == from {
            continue;
        }
        for (key, _) in keys {
            reasons.push(
                [
                    "The entity ancestor \"", ancestor.type_name, "\" in subgraph \"", from,
                    "\" does not satisfy the key field set \"", key, "\" to access subgraph \"", target, "\".",
                ]
                .concat(),
            );
        }
    }
    if !has_target {
        reasons.push(no_targets_with_field(ancestor.type_name, &[from], &field.coordinates()));
    }
    reasons.push(no_other_ancestors(field));
    if field.type_name != ancestor.type_name {
        reasons.push(no_target_entities(field.type_name));
    }
    reasons
}

fn no_targets_with_field(type_name: &str, subgraphs: &[&str], coordinates: &str) -> String {
    [
        "The entity ancestor \"", type_name, "\" in subgraph", plural(subgraphs.len()), " \"",
        &subgraphs.join(QUOTATION_JOIN),
        "\" has no accessible target entities (resolvable @key directives) in the subgraphs where \"", coordinates,
        "\" is defined.",
    ]
    .concat()
}

/// The reasons below a root field that several subgraphs share.
pub fn shared_reasons(
    root_coordinates: &str,
    root_subgraphs: &[&str],
    field: &UnresolvableField,
    ancestor: &Ancestor,
) -> Vec<String> {
    let mut reasons = definition_reasons(root_coordinates, root_subgraphs, field);
    let coordinates = field.coordinates();
    let is_entity = field.type_name == ancestor.type_name;
    let mut has_target = false;
    for (target, keys) in &ancestor.targets {
        if !field.is_in(target) {
            continue;
        }
        has_target = true;
        let mut others = ancestor.subgraphs.clone();
        others.retain(|subgraph| subgraph != target);
        let (mut satisfied, mut unsatisfied) = (Vec::new(), Vec::new());
        for (key, satisfying) in keys {
            if is_entity || satisfying.is_empty() {
                if is_entity && others.is_empty() {
                    continue;
                }
                unsatisfied.push(
                    [
                        "The entity ancestor", plural(others.len()), " \"", ancestor.type_name, "\" in subgraph",
                        plural(others.len()), " \"", &others.join(QUOTATION_JOIN), "\"", if is_entity { "" } else { " " },
                        if others.len() > 1 { " do" } else { " does" }, " not satisfy the key field set \"", key,
                        "\" to access subgraph \"", target, "\".",
                    ]
                    .concat(),
                );
                continue;
            }
            let mut sources = satisfying.clone();
            sources.retain(|subgraph| subgraph != target);
            if sources.is_empty() {
                continue;
            }
            satisfied.push(
                [
                    "The entity ancestor \"", ancestor.type_name, "\" in subgraph", plural(sources.len()), " \"",
                    &sources.join(QUOTATION_JOIN), if sources.len() > 1 { "\" are" } else { "\" is" },
                    " able to satisfy at least one key field set to access subgraph \"", target,
                    "\", but this still does not provide a route to resolve \"", &coordinates, "\".",
                ]
                .concat(),
            );
        }
        reasons.append(if satisfied.is_empty() { &mut unsatisfied } else { &mut satisfied });
    }
    if !has_target {
        reasons.push(no_targets_with_field(ancestor.type_name, &ancestor.subgraphs, &coordinates));
    }
    reasons.push(no_other_ancestors(field));
    if !is_entity {
        reasons.push(no_target_entities(field.type_name));
    }
    reasons
}
