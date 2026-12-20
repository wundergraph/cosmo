//! Names of things as messages spell them.
use syntax::ast::{Kind, Type, Value};
use syntax::interner::{Interner, Sym};
use syntax::names;
use syntax::printer::print_type;

pub fn coordinates(names: &Interner, parent: Sym, child: Sym) -> String {
    [names.text(parent), ".", names.text(child)].concat()
}

/// `Parent.field(argument: ...)`, or `Parent(argument: ...)` without a field.
pub fn argument_coordinates(names: &Interner, parent: Sym, field: Sym, argument: Sym) -> String {
    let dot = if field == names::EMPTY { "" } else { "." };
    [names.text(parent), dot, names.text(field), "(", names.text(argument), ": ...)"].concat()
}

pub fn type_text(names: &Interner, of_type: Type) -> String {
    let mut output = String::new();
    print_type(&mut output, of_type, names);
    output
}

pub fn texts<'a>(names: &'a Interner, symbols: &[Sym]) -> Vec<&'a str> {
    symbols.iter().map(|symbol| names.text(*symbol)).collect()
}

/// `Object`, `Interface` and so on.
pub fn kind_name(kind: Kind) -> &'static str {
    match kind {
        Kind::Schema => "SchemaDefinition",
        Kind::Scalar => "Scalar",
        Kind::Object => "Object",
        Kind::Interface => "Interface",
        Kind::Union => "Union",
        Kind::Enum => "Enum",
        Kind::Input => "Input Object",
        Kind::Directive => "Directive definition",
        Kind::Operation => "OperationDefinition",
        Kind::Fragment => "FragmentDefinition",
    }
}

/// The kind of a type definition as the syntax tree of graphql-js names it.
pub fn kind_node_name(kind: Kind) -> &'static str {
    match kind {
        Kind::Schema => "SchemaDefinition",
        Kind::Scalar => "ScalarTypeDefinition",
        Kind::Object => "ObjectTypeDefinition",
        Kind::Interface => "InterfaceTypeDefinition",
        Kind::Union => "UnionTypeDefinition",
        Kind::Enum => "EnumTypeDefinition",
        Kind::Input => "InputObjectTypeDefinition",
        Kind::Directive => "DirectiveDefinition",
        Kind::Operation => "OperationDefinition",
        Kind::Fragment => "FragmentDefinition",
    }
}

/// The kind of a value as the syntax tree of graphql-js names it.
pub fn value_node_name(value: Value) -> &'static str {
    match value {
        Value::Absent => "undefined",
        Value::Null => "NullValue",
        Value::Boolean(_) => "BooleanValue",
        Value::Int(_) => "IntValue",
        Value::Float(_) => "FloatValue",
        Value::String(_) | Value::Block(_) => "StringValue",
        Value::Enum(_) => "EnumValue",
        Value::Variable(_) => "Variable",
        Value::List(_) => "ListValue",
        Value::Object(_) => "ObjectValue",
    }
}

/// English ordinals by the last digit alone, so 11 is "11st".
pub fn ordinal(number: usize) -> String {
    let suffix = match number % 10 {
        1 => "st",
        2 => "nd",
        3 => "rd",
        _ => "th",
    };
    [number.to_string().as_str(), suffix].concat()
}

/// Types every schema may use without defining them.
pub fn is_base_scalar(name: Sym) -> bool {
    matches!(
        name,
        names::ANY_SCALAR
            | names::ENTITIES_SCALAR
            | names::BOOLEAN_SCALAR
            | names::CONTEXT_FIELD_VALUE
            | names::FLOAT_SCALAR
            | names::ID_SCALAR
            | names::INT_SCALAR
            | names::FEDERATION_POLICY
            | names::FIELD_SET_SCALAR
            | names::SCOPE_SCALAR
            | names::STRING_SCALAR
    )
}

/// The text of a string value, block or not.
pub fn string_of(value: Value) -> Option<Sym> {
    match value {
        Value::String(text) | Value::Block(text) => Some(text),
        _ => None,
    }
}

/// `parseInt`: the digits the text starts with. Values are validated as integers before.
pub fn integer(text: &str) -> f64 {
    let (sign, digits) = match text.strip_prefix('-') {
        Some(digits) => (-1.0, digits),
        None => (1.0, text),
    };
    let mut number = 0.0;
    for digit in digits.bytes() {
        if !digit.is_ascii_digit() {
            break;
        }
        number = number * 10.0 + (digit - b'0') as f64;
    }
    sign * number
}
