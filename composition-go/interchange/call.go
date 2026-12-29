// One request to the engine.
package interchange

type CallKind uint8

const (
	CallKindFederate CallKind = iota
	CallKindNormalize
	CallKindContract
	CallKindWithContracts
)

type SubgraphSource struct {
	// `None` is a schema that does not belong to any graph.
	Name    string
	HasName bool
	Sdl     Encoded
}

type Contract struct {
	Name    string
	Exclude []string
	Include []string
}

type Call struct {
	Kind      CallKind
	Subgraphs []SubgraphSource
	// The contract of a `Contract` call, and those of a `WithContracts` call.
	Contracts                      []Contract
	IgnoreExternalKeys             bool
	DisableResolvabilityValidation bool
}

func ReadCall(text string) (Call, string, bool) {
	reader := NewReader(text)
	call := Call{}
	var contract *Contract
	isFirst := true
	for {
		key, hasKey, failure, ok := reader.NextKey(isFirst)
		if !ok {
			return Call{}, failure, false
		}
		if !hasKey {
			break
		}
		isFirst = false
		switch key {
		case "kind":
			kind, failure, ok := reader.String()
			if !ok {
				return Call{}, failure, false
			}
			switch kind {
			case "normalize":
				call.Kind = CallKindNormalize
			case "contract":
				call.Kind = CallKindContract
			case "with-contracts":
				call.Kind = CallKindWithContracts
			default:
				call.Kind = CallKindFederate
			}
		case "subgraphs":
			for {
				hasItem, failure, ok := reader.NextItem(len(call.Subgraphs) == 0)
				if !ok {
					return Call{}, failure, false
				}
				if !hasItem {
					break
				}
				subgraph, failure, ok := readSubgraph(&reader)
				if !ok {
					return Call{}, failure, false
				}
				call.Subgraphs = append(call.Subgraphs, subgraph)
			}
		case "contract":
			read, failure, ok := readContract(&reader)
			if !ok {
				return Call{}, failure, false
			}
			contract = &read
		case "contracts":
			for {
				hasItem, failure, ok := reader.NextItem(len(call.Contracts) == 0)
				if !ok {
					return Call{}, failure, false
				}
				if !hasItem {
					break
				}
				contract, failure, ok := readContract(&reader)
				if !ok {
					return Call{}, failure, false
				}
				call.Contracts = append(call.Contracts, contract)
			}
		case "options":
			if failure, ok := readOptions(&reader, &call); !ok {
				return Call{}, failure, false
			}
		default:
			if failure, ok := reader.Skip(); !ok {
				return Call{}, failure, false
			}
		}
	}
	if failure, ok := reader.End(); !ok {
		return Call{}, failure, false
	}
	switch {
	case call.Kind == CallKindNormalize && len(call.Subgraphs) == 0:
		return Call{}, "A normalize call needs a subgraph.", false
	case call.Kind == CallKindContract:
		if contract == nil {
			return Call{}, "A contract call needs a contract.", false
		}
		call.Contracts = []Contract{*contract}
	}
	return call, "", true
}

func readOptions(reader *Reader, call *Call) (string, bool) {
	isFirst := true
	for {
		key, hasKey, failure, ok := reader.NextKey(isFirst)
		if !ok {
			return failure, false
		}
		if !hasKey {
			break
		}
		isFirst = false
		switch key {
		case "ignoreExternalKeys":
			value, failure, ok := reader.Boolean()
			if !ok {
				return failure, false
			}
			call.IgnoreExternalKeys = value
		case "disableResolvabilityValidation":
			value, failure, ok := reader.Boolean()
			if !ok {
				return failure, false
			}
			call.DisableResolvabilityValidation = value
		default:
			if failure, ok := reader.Skip(); !ok {
				return failure, false
			}
		}
	}
	return "", true
}

func readSubgraph(reader *Reader) (SubgraphSource, string, bool) {
	subgraph := SubgraphSource{}
	isFirst := true
	for {
		key, hasKey, failure, ok := reader.NextKey(isFirst)
		if !ok {
			return SubgraphSource{}, failure, false
		}
		if !hasKey {
			break
		}
		isFirst = false
		switch key {
		case "name":
			name, hasName, failure, ok := reader.OptionalString()
			if !ok {
				return SubgraphSource{}, failure, false
			}
			subgraph.Name, subgraph.HasName = name, hasName
		case "sdl":
			sdl, failure, ok := reader.Encoded()
			if !ok {
				return SubgraphSource{}, failure, false
			}
			subgraph.Sdl = sdl
		default:
			if failure, ok := reader.Skip(); !ok {
				return SubgraphSource{}, failure, false
			}
		}
	}
	return subgraph, "", true
}

func readContract(reader *Reader) (Contract, string, bool) {
	contract := Contract{}
	isFirst := true
	for {
		key, hasKey, failure, ok := reader.NextKey(isFirst)
		if !ok {
			return Contract{}, failure, false
		}
		if !hasKey {
			break
		}
		isFirst = false
		switch key {
		case "name":
			name, failure, ok := reader.String()
			if !ok {
				return Contract{}, failure, false
			}
			contract.Name = name
		case "exclude":
			exclude, failure, ok := reader.Strings()
			if !ok {
				return Contract{}, failure, false
			}
			contract.Exclude = exclude
		case "include":
			include, failure, ok := reader.Strings()
			if !ok {
				return Contract{}, failure, false
			}
			contract.Include = include
		default:
			if failure, ok := reader.Skip(); !ok {
				return Contract{}, failure, false
			}
		}
	}
	return contract, "", true
}
