// `compose <calls.jsonl> [results.jsonl]` answers every line of the first file with a line of JSON.
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
	"unsafe"

	"github.com/wundergraph/cosmo/composition-go/compose"
	"github.com/wundergraph/cosmo/composition-go/interchange"
	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/normalize"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

func runNormalize(call *interchange.Call, writer *interchange.Writer) {
	workspace := normalize.NewWorkspace()
	source := &call.Subgraphs[0]
	var sdl []byte
	source.Sdl.Decode(&sdl)
	var name syntax.Sym
	if source.HasName {
		name = workspace.Names.Intern(source.Name)
	} else {
		name = syntax.NotApplicable
	}
	options := normalize.Options{IgnoreExternalKeys: call.IgnoreExternalKeys}
	// `sdl` is not changed again, and the parser keeps no part of it, so it is read in place like `&sdl` in Rattle.
	definitions, error_, ok := syntax.Parse(unsafe.String(unsafe.SliceData(sdl), len(sdl)), workspace.Names, workspace.Ast)
	if !ok {
		error_ := messages.SubgraphInvalidSyntaxError(strings.Join([]string{"Syntax Error: ", error_}, ""))
		interchange.WriteFailure(writer, workspace.Names, []string{error_}, nil)
		return
	}
	normalized := normalize.Normalize(workspace, name, definitions, options)
	if len(normalized.Errors) != 0 {
		interchange.WriteFailure(writer, workspace.Names, normalized.Errors, normalized.Warnings)
		return
	}
	interchange.WriteSubgraph(writer, workspace.Names, workspace.Schemas, normalized.Subgraph)
	writer.Key("success")
	writer.Boolean(true)
	writer.Key("warnings")
	interchange.WriteWarnings(writer, workspace.Names, normalized.Warnings)
}

// Writes the fields of a result within an object that is already open.
func writeResult(
	writer *interchange.Writer,
	workspace *normalize.Workspace,
	federation *compose.Federation,
	composition *compose.Composition,
	failure *compose.Failure,
	ok bool,
) {
	if ok {
		interchange.WriteComposition(
			writer,
			workspace.Names,
			&composition.Schemas,
			federation.Subgraphs,
			workspace.Schemas,
			composition.Warnings,
		)
	} else {
		interchange.WriteFailure(writer, workspace.Names, failure.Errors, failure.Warnings)
	}
}

// A call whose subgraphs are merged, so that its text is no longer needed.
type merged struct {
	workspace *normalize.Workspace
	kind      interchange.CallKind
	options   compose.FederationOptions
	contracts []compose.ContractInput
	// `Err` when `nil`, with the failure in `failure`.
	federation *compose.Federation
	failure    compose.Failure
}

func merge(call *interchange.Call) *merged {
	workspace := normalize.NewWorkspace()
	subgraphs := make([]syntax.Sym, 0, len(call.Subgraphs))
	for index := range call.Subgraphs {
		source := &call.Subgraphs[index]
		subgraphs = append(subgraphs, workspace.Names.Intern(source.Name))
	}
	options := compose.FederationOptions{
		IgnoreExternalKeys:             call.IgnoreExternalKeys,
		DisableResolvabilityValidation: call.DisableResolvabilityValidation,
	}
	contracts := make([]compose.ContractInput, 0, len(call.Contracts))
	for index := range call.Contracts {
		contract := &call.Contracts[index]
		name := workspace.Names.Intern(contract.Name)
		exclude := make([]syntax.Sym, 0, len(contract.Exclude))
		for _, tag := range contract.Exclude {
			exclude = append(exclude, workspace.Names.Intern(tag))
		}
		include := make([]syntax.Sym, 0, len(contract.Include))
		for _, tag := range contract.Include {
			include = append(include, workspace.Names.Intern(tag))
		}
		contracts = append(contracts, compose.ContractInput{Name: name, Exclude: exclude, Include: include})
	}
	readSdl := func(position int, sdl *[]byte) { call.Subgraphs[position].Sdl.Decode(sdl) }
	hasContracts := call.Kind != interchange.CallKindFederate
	federation, failure, _ := compose.NewFederation(workspace, subgraphs, readSdl, options, hasContracts)
	return &merged{workspace: workspace, kind: call.Kind, options: options, contracts: contracts, federation: federation, failure: failure}
}

// `room` is an empty string to print to.
func runFederate(merged *merged, room []byte, writer *interchange.Writer) {
	workspace, kind, options, contracts := merged.workspace, merged.kind, merged.options, merged.contracts
	federation := merged.federation
	if federation == nil {
		interchange.WriteFailure(writer, workspace.Names, merged.failure.Errors, merged.failure.Warnings)
		return
	}
	if kind == interchange.CallKindContract && len(contracts) == 1 {
		composition, failure, ok := federation.ComposeContract(workspace, &contracts[0])
		writeResult(writer, workspace, federation, &composition, &failure, ok)
		return
	}
	composition, failure, ok := federation.Compose(workspace, options, room)
	if kind == interchange.CallKindWithContracts && ok {
		writer.Key("contracts")
		writer.Open('[')
		for index := range contracts {
			contract := &contracts[index]
			writer.Open('{')
			writer.Key("name")
			writer.String(workspace.Names.Text(contract.Name))
			writer.Key("result")
			writer.Open('{')
			contractComposition, contractFailure, contractOk := federation.ComposeContract(workspace, contract)
			writeResult(writer, workspace, federation, &contractComposition, &contractFailure, contractOk)
			writer.Close('}')
			writer.Close('}')
		}
		writer.Close(']')
	}
	writeResult(writer, workspace, federation, &composition, &failure, ok)
}

func run(line []byte, writer *interchange.Writer) {
	writer.Open('{')
	// Read in place like `&line` in Rattle: no value of the call keeps a part of the text once `call` is dropped,
	// so its memory can become `room` below.
	call, error_, ok := interchange.ReadCall(unsafe.String(unsafe.SliceData(line), len(line)))
	switch {
	case ok && call.Kind == interchange.CallKindNormalize:
		runNormalize(&call, writer)
	case ok:
		merged := merge(&call)
		call = interchange.Call{}
		// The text's memory is used again, since the schema is about as long.
		room := line
		room = room[:0]
		runFederate(merged, room, writer)
	default:
		writer.Key("thrown")
		writer.String(error_)
	}
	writer.Close('}')
	writer.EndLine()
}

// `BufRead::read_until`: appends everything up to and including `delimiter`, and returns how many bytes that was.
func readUntil(calls *bufio.Reader, delimiter byte, line *[]byte) int {
	read := 0
	for {
		chunk, err := calls.ReadSlice(delimiter)
		// Doubles like a Rust `Vec`, where `append` would grow a long line by a quarter at a time.
		if len(*line)+len(chunk) > cap(*line) {
			grown := make([]byte, len(*line), max(2*cap(*line), len(*line)+len(chunk)))
			copy(grown, *line)
			*line = grown
		}
		*line = append(*line, chunk...)
		read += len(chunk)
		if err == nil || err == io.EOF {
			return read
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			panic("the calls can be read")
		}
	}
}

// Longer lines grow as they are read.
const lineRoom = 64 << 10

func main() {
	arguments := os.Args
	if len(arguments) < 2 {
		fmt.Fprintln(os.Stderr, "usage: compose <calls.jsonl> [results.jsonl]")
		os.Exit(2)
	}
	input := arguments[1]
	calls, err := os.Open(input)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", input, err)
		os.Exit(2)
	}
	// Room for most calls, so that a long one is copied only a few times as it grows.
	unread := 0
	if metadata, err := calls.Stat(); err == nil {
		unread = int(metadata.Size())
	}
	reader := bufio.NewReader(calls)
	var target io.Writer
	if len(arguments) > 2 {
		file, err := os.Create(arguments[2])
		if err != nil {
			panic("the results file can be created")
		}
		target = file
	} else {
		target = os.Stdout
	}
	writer := interchange.NewWriter(bufio.NewWriter(target))
	for {
		line := make([]byte, 0, min(unread, lineRoom))
		length := readUntil(reader, '\n', &line)
		if length == 0 {
			break
		}
		unread = max(unread-length, 0)
		if !utf8.Valid(line) {
			panic("the calls are UTF-8")
		}
		run(line, writer)
	}
	writer.Flush()
}
