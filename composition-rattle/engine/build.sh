#!/usr/bin/env bash
# Builds the engine without checking its proofs, which takes seconds: build.sh [option]...
# RATTLE is the compiler, and RATTLE_SOURCE its repository.
set -euo pipefail
cd "$(dirname "$0")"
source=${RATTLE_SOURCE:-rattle}
compiler=${RATTLE:-$source/build/rattle}
library=$source/library

crates=(
    "core=$library/core/src/lib.rt"
    "os=$library/os/src/lib.rt,core"
    "access=$library/access/src/lib.rt,core,os"
    "heap=$library/heap/src/lib.rt,core,access,os"
    "global=$library/global/src/lib.rt,core"
    "alloc=$library/alloc/src/lib.rt,core,global"
    "std=$library/std/src/lib.rt,core,access,alloc,global,heap,os"
    "scopes=scopes/src/lib.rt,core,std"
    "syntax=syntax/src/lib.rs,core,std"
    "messages=messages/src/lib.rs,core,std"
    "subgraph=subgraph/src/lib.rs,core,std,syntax,scopes"
    "normalize=normalize/src/lib.rs,core,std,syntax,scopes,messages,subgraph"
    "merge=merge/src/lib.rs,core,std,syntax,scopes,messages,subgraph"
    "supergraph=supergraph/src/lib.rs,core,std,syntax,scopes,messages,subgraph,merge"
    "resolvability=resolvability/src/lib.rs,core,std,syntax,messages,subgraph,merge"
    "compose=compose/src/lib.rs,core,std,syntax,messages,subgraph,normalize,merge,supergraph,resolvability"
    "interchange=interchange/src/lib.rs,core,std,syntax,scopes,subgraph,supergraph"
)

# build NAME ROOT[,DEPENDENCY]... [OPTION]...
build() {
    "$compiler" build --unproved --crate-name "$1" --output "out/$1" \
        --library-crates core,os,access,heap,global,alloc,std "${@:3}" "${crates[@]}" "$1=$2"
}

mkdir -p out
build cli cli/src/main.rs,core,std,syntax,messages,normalize,interchange,compose -O3 "$@"
build reprint reprint/src/main.rs,core,std,syntax "$@"
