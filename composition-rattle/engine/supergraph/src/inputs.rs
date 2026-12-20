//! Arguments and input fields. One that some subgraph does not know can't be part of the graph.
use merge::model::{Instances, MergedDirective, MergedField, MergedInput};
use merging::{Definition, Verdict, merge_input};
use messages::composite::{RequiredInputValue, invalid_required_input_value_error};
use messages::errors;
use syntax::ast::Value;
use syntax::interner::Sym;
use syntax::names;

use crate::nodes::Node;
use crate::{Audience, Builder};

impl<'a> Builder<'a> {
    /// Prints an input value. Returns false if it is invalid.
    pub fn print_input(&mut self, audience: Audience, position: u32) -> bool {
        let input = &self.graph.inputs[position as usize];
        let names = self.names;
        let graph = self.graph;
        let coordinates = || graph.input_coordinates(names, position);
        let (mut description, error) = self.description(input.extras, input.description, coordinates);
        let location =
            if input.is_argument { names::ARGUMENT_DEFINITION_UPPER } else { names::INPUT_FIELD_DEFINITION_UPPER };
        if input.parent == names::EMPTY {
            // Arguments of directive definitions lose their descriptions.
            description = syntax::ast::Description::Absent;
        } else if audience == Audience::Router {
            self.report_all(error);
        }
        let printer = self.printer(audience);
        printer.description(description);
        printer.output.push_str(names.text(input.name));
        printer.output.push_str(": ");
        printer.of_type(input.of_type);
        if input.includes_default && input.default != Value::Absent {
            printer.output.push_str(" = ");
            printer.value(input.default);
        }
        if input.extras == merge::model::NONE && !self.marks.inputs.contains(position as usize) {
            return true;
        }
        let node = Node::new(input.extras, location, self.marks.inputs.contains(position as usize));
        self.print_directives(audience, node, input.parent != names::EMPTY, coordinates)
    }

    /// Prints arguments on one line, or each on its own line if any of them contains a line break.
    pub fn print_arguments(&mut self, audience: Audience, arguments: &[u32]) -> bool {
        if arguments.is_empty() {
            return true;
        }
        let start = self.printer(audience).output.len();
        let mut is_valid = true;
        for (index, argument) in arguments.iter().enumerate() {
            self.printer(audience).output.push_str(if index == 0 { "(" } else { ", " });
            is_valid &= self.print_input(audience, *argument);
        }
        let printer = self.printer(audience);
        printer.output.push(')');
        if !printer.output[start..].contains('\n') {
            return is_valid;
        }
        printer.output.truncate(start);
        printer.output.push_str("(\n");
        let outer = printer.indent;
        let indent = if outer.is_empty() { "  " } else { "    " };
        printer.indent = indent;
        self.is_silent = true;
        for (index, argument) in arguments.iter().enumerate() {
            let output = &mut self.printer(audience).output;
            if index > 0 {
                output.push('\n');
            }
            output.push_str(indent);
            self.print_input(audience, *argument);
        }
        self.is_silent = false;
        let printer = self.printer(audience);
        printer.indent = outer;
        printer.output.push('\n');
        printer.output.push_str(outer);
        printer.output.push(')');
        is_valid
    }

    /// The names of the subgraphs in `all` that are not in `some`.
    fn missing_subgraphs(&self, all: &[u32], some: Instances) -> Vec<&'a str> {
        let mut missing = Vec::new();
        for subgraph in all {
            if !self.graph.instances_of(some).any(|instance| instance.subgraph == *subgraph) {
                missing.push(self.subgraph_name(*subgraph));
            }
        }
        missing
    }

    fn requiring_subgraphs(&self, input: &MergedInput) -> Vec<&'a str> {
        let mut requiring = Vec::new();
        for instance in self.graph.instances_of(input.instances) {
            if instance.is_required {
                requiring.push(self.subgraph_name(instance.subgraph));
            }
        }
        requiring
    }

    pub fn required_input(&self, input: &MergedInput, all: &[u32]) -> RequiredInputValue<'a> {
        RequiredInputValue {
            name: self.text(input.name),
            required_subgraphs: self.requiring_subgraphs(input),
            missing_subgraphs: self.missing_subgraphs(all, input.instances),
        }
    }

    /// Who defines an argument, input field or enum value.
    pub fn definitions(&self, instances: Instances) -> Vec<Definition> {
        let mut definitions = Vec::with_capacity(instances.count as usize);
        for instance in self.graph.instances_of(instances) {
            definitions.push(Definition { subgraph: instance.subgraph, is_required: instance.is_required });
        }
        definitions
    }

    pub fn subgraphs_of(&self, instances: Instances) -> Vec<u32> {
        self.graph.instances_of(instances).map(|instance| instance.subgraph).collect()
    }

    /// Prints the arguments that all subgraphs with the field know, and returns them.
    pub fn print_field_arguments(&mut self, field: &'a MergedField) -> Vec<u32> {
        let graph = self.graph;
        let mut included: Vec<u32> = Vec::with_capacity(field.arguments.len());
        let mut invalid: Vec<RequiredInputValue> = Vec::new();
        if field.arguments.is_empty() {
            return included;
        }
        let holders = self.subgraphs_of(field.instances);
        let mut verdicts: Vec<Verdict> = Vec::with_capacity(field.arguments.len());
        for position in &field.arguments {
            let argument = &graph.inputs[*position as usize];
            let verdict = merge_input(&self.definitions(argument.instances), &holders);
            if !argument.defines_context && verdict == Verdict::Kept {
                included.push(*position);
            }
            verdicts.push(verdict);
        }
        // Errors come in the order of the arguments, so those before the first error have to be printed first.
        let mut context_errors: Vec<String> = Vec::new();
        for (position, verdict) in field.arguments.iter().zip(&verdicts) {
            let argument = &graph.inputs[*position as usize];
            if argument.defines_context {
                let requiring = self.requiring_subgraphs(argument);
                if !requiring.is_empty() {
                    let mut defining: Vec<&str> = Vec::new();
                    for instance in graph.instances_of(argument.instances) {
                        if instance.defines_context {
                            defining.push(self.subgraph_name(instance.subgraph));
                        }
                    }
                    let coordinates = graph.input_coordinates(self.names, *position);
                    context_errors.push(errors::required_context_argument_error(&coordinates, &defining, &requiring));
                }
            } else if *verdict == Verdict::Conflict && argument.of_type.is_required() {
                // Otherwise the types couldn't be merged, which is an error already.
                invalid.push(self.required_input(argument, &holders));
            }
        }
        self.errors.append(&mut context_errors);
        self.print_arguments(Audience::Router, &included);
        if !invalid.is_empty() {
            let coordinates = subgraph::text::coordinates(self.names, field.parent, field.name);
            self.errors.push(invalid_required_input_value_error("field", &coordinates, &invalid, true));
        } else if !included.is_empty() {
            let arguments: Vec<Sym> = included.iter().map(|position| graph.inputs[*position as usize].name).collect();
            self.configuration(field.parent, field.name).arguments = arguments;
        }
        included
    }

    /// The arguments of a directive that all subgraphs with the directive know. `None` if they are invalid.
    pub fn directive_arguments(&mut self, directive: &MergedDirective) -> Option<Vec<u32>> {
        let graph = self.graph;
        let mut included: Vec<u32> = Vec::new();
        let mut invalid: Vec<RequiredInputValue> = Vec::new();
        for position in &directive.arguments {
            let argument = &graph.inputs[*position as usize];
            match merge_input(&self.definitions(argument.instances), &directive.subgraphs) {
                Verdict::Kept => included.push(*position),
                Verdict::Conflict => invalid.push(self.required_input(argument, &directive.subgraphs)),
                Verdict::Dropped => {}
            }
        }
        if invalid.is_empty() {
            return Some(included);
        }
        let name = ["@", self.text(directive.name)].concat();
        self.errors.push(invalid_required_input_value_error("directive definition", &name, &invalid, true));
        None
    }
}
