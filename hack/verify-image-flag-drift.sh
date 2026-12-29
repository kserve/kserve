#!/bin/bash

# Copyright 2026 The KServe Contributors
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Detects CLI flag drift when a container image tag is bumped.
#
# The flags our manifests render are a contract with a binary we do not build.
# When upstream retires one, nothing here fails until the pod crash-loops on a
# cluster - often only under a config CI never exercises, like TLS or a GPU.
#
# For every image whose tag changed against BASE_REF this checks that
#   1. the new tag exists in the registry,
#   2. an app.kubernetes.io/version annotation governing that image still
#      tracks the tag - the llmisvc controller gates its flag migrations on
#      that annotation rather than on the image, so a stale one leaves the
#      migrations dormant against a binary that needs them,
#   3. the new binary still accepts every flag our manifests pass it,
#   4. vllm-rs still refuses exactly the flags withheld for Rust compatibility.
#      Either direction of confirmed drift blocks the bump.
#
# Checks 1 and 2 fail the build, and only on an unambiguous answer. They differ
# deliberately when the answer cannot be had: an unparseable manifest blocks,
# because the annotation check is required and an unreadable file leaves it
# unperformed, while a registry that will not answer does not, because it says
# nothing about the tag either way.
#
# Check 3 is advisory: it reads what the manifests declare rather than what the
# controller finally renders, so a flag stripped by a version-gated migration,
# or set in a branch of a shell script that the new version skips, would report
# as a false failure. That is the one prerequisite for promoting it with
# REPLAY_BLOCKING=1. The exception is a command the old image had and
# the new one does not: no container on it starts, whatever the flags, so that
# blocks.
#
# How flags are replayed depends on the parser, which one run with a made-up
# flag identifies. Parsers that stop at the first unknown flag (pflag, Go's flag
# package, getopt, click) get one `--flag --help` probe per flag. argparse prints
# help before it looks for unknown flags, so for it the whole argv runs once and
# the "unrecognized arguments" line names every flag it does not know.
#
# A shell entrypoint is replayed through the command its script launches, read
# statically: the exec line, with the variables the script or the container env
# sets expanded and a stand-in value where a template or an unset variable
# decides one.
#
# Out of scope: images pinned across split image/tag chart values.
#
# Usage: BASE_REF=origin/master ENGINE=docker hack/verify-image-flag-drift.sh
#        BASE_REF=<sha>^ HEAD_REF=<sha> ... to replay a past bump

set -euo pipefail

# Namerefs need bash 4.3; macOS ships 3.2 as /bin/bash.
if ((BASH_VERSINFO[0] < 4 || (BASH_VERSINFO[0] == 4 && BASH_VERSINFO[1] < 3))); then
    echo "verify-image-flag-drift: needs bash 4.3 or newer, this is ${BASH_VERSION}" >&2
    exit 1
fi

BASE_REF=${BASE_REF:-origin/master}
HEAD_REF=${HEAD_REF:-HEAD}
ENGINE=${ENGINE:-docker}
YQ=${YQ:-yq}
REPLAY_BLOCKING=${REPLAY_BLOCKING:-0}
# Bounds runs that load a whole framework before parsing: vLLM takes about 15 s
# to import on a laptop, and runners are slower.
REPLAY_TIMEOUT=${REPLAY_TIMEOUT:-180}
# Passed next to the real flags. No parser knows it, so one that got as far as
# checking for unknown flags has to name it, and its absence means it never did.
CANARY="--kserve-flag-drift-canary"
VERSION_ANNOTATION="app.kubernetes.io/version"
SCAN_PATHS=(config charts docs/samples test)
HACK_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

CHANGED_FILES=""
blocking=0 # fails the build
advisory=0 # reported, does not fail the build

# Images replayed on a smaller build of the same release. The CUDA vLLM image is
# about 9 GB compressed against 1.6 GB for the CPU one, both build the CLI from
# the same vllm source, and the controller already swaps in the CPU build for
# services without a GPU. The registry check still runs against the real image.
declare -A STAND_IN=(
    [docker.io/vllm/vllm-openai]=docker.io/vllm/vllm-openai-cpu
)

# The image the replay runs on, kept for the next bump that needs it. Only one
# is held at a time: a runner fits a few GPU images at most.
HELD=""
HELD_OURS=0 # this run pulled it, so it may delete it

# A tooling failure must never read as "no drift".
die() {
    echo "verify-image-flag-drift: $*" >&2
    exit 1
}

not_in() {
    comm -23 <(echo "$1") <(echo "$2")
}


# --------------------------------------------------------------------------
# Image references
# --------------------------------------------------------------------------

# "<repo>\t<version>", where version is whatever identifies the build: a tag, a
# digest, or both. Splitting on the last colon instead puts the digest algorithm
# into the repository name, so repo:v1@sha256:aaa and repo:v2@sha256:bbb look
# like unrelated repositories and a bump between them reads as a new image.
split_image() {
    local image=$1 ref=$1 digest="" repo tag=""
    [[ $image == *@* ]] && {
        ref=${image%%@*}
        digest=${image#*@}
    }
    # A colon in the final path segment is a tag; earlier it is a registry port.
    if [[ ${ref##*/} == *:* ]]; then
        repo=${ref%:*}
        tag=${ref##*:}
    else
        repo=$ref
    fi
    printf '%s\t%s\n' "$repo" "${tag}${digest:+@${digest}}"
}

image_ref() {
    local repo=$1 version=$2
    [[ $version == @* ]] && {
        echo "${repo}${version}"
        return
    }
    echo "${repo}:${version}"
}

version_label() {
    local version=$1
    [[ $version == @* ]] && {
        echo "${version:1:14}…"
        return
    }
    echo "${version%%@*}"
}

# Docker resolves bare names to Docker Hub implicitly, podman refuses them, and
# the manifests use both styles. Qualifying keeps the two engines agreeing.
qualify() {
    local image=$1 first=${1%%/*}
    [[ $image == */* && ($first == *.* || $first == *:* || $first == localhost) ]] && {
        echo "$image"
        return
    }
    [[ $image == */* ]] && echo "docker.io/${image}" || echo "docker.io/library/${image}"
}

# "<file>\t<repo>\t<version>" for every concrete reference at the given ref.
# Locations are kept rather than a flat set: a repository can carry different
# tags in different files, and a set difference over the whole tree would hide a
# bump landing on a tag already present elsewhere.
image_locations() {
    local ref=$1 hits rc=0 line file image
    hits=$(git grep -I -E '^[[:space:]]*-?[[:space:]]*image:[[:space:]]' "$ref" -- "${SCAN_PATHS[@]}") || rc=$?
    # git grep exits 1 for "no matches" and 128 for a real failure - a bad ref, a
    # shallow clone, a broken checkout. Swallowing those turns an unverified run
    # into a green "no image tag changes".
    ((rc > 1)) && die "git grep failed for ref '${ref}' (exit ${rc}); cannot read image references"
    while IFS= read -r line; do
        line=${line#"$ref":} # git grep prefixes each hit with the rev
        file=${line%%:*}
        # Manifests only: the same pattern matches prose in READMEs and ko
        # configmaps, where docs/samples carries `{username}/torchserve:latest`.
        [[ $file =~ \.ya?ml$ ]] || continue
        image=$(sed -E 's/.*image:[[:space:]]*"?([^"[:space:]]+).*/\1/' <<<"${line#*:}")
        [[ $image == *'{{'* || $image == *'$'* || $image == *'{'* ]] && continue
        [[ ${image##*/} == *:* || $image == *@* ]] || continue
        printf '%s\t%s\n' "$file" "$(split_image "$image")"
    done <<<"$hits" | sort -u
}

# --------------------------------------------------------------------------
# Reading manifests
# --------------------------------------------------------------------------

strip_template() {
    sed -E 's/\{\{[^}]*\}\}//g' <<<"$1" | sed -E 's/^[[:space:]]+|[[:space:]]+$//g'
}

# "<argv prefix>\t<flag>" for every flag the manifests pass to the image, paired
# with the command it actually reaches. The prefix is the leading run of non-flag
# entries in `command`, so a subcommand-scoped flag and a container overriding
# the image entrypoint are both judged against the right binary.
#
# Only `command` contributes the prefix. A container inheriting the entrypoint
# and putting a subcommand in `args` would replay bare; nothing does that today,
# and the failure mode is a missed finding rather than a false one.
#
# The yq groups are concatenated into one array before streaming: as separate
# comma branches yq drops the later ones when an earlier is empty, silently
# losing every flag from a container with args but no command. A multi-line
# element travels base64-encoded, in place, since a shell script needs the
# arguments around it; for any other entrypoint it is a config blob, dropped.
# The env values a shell launch can expand come along.
contexts_for() {
    local repo=$1 file line kind value text
    shift
    for file in "$@"; do
        local -a cmd=() args=()
        local -A container_env=()
        while IFS= read -r line; do
            kind=${line:0:1}
            value=${line:1}
            case $kind in
            C) cmd+=("$value") ;;
            A) args+=("$value") ;;
            c | a)
                # The x keeps the trailing newline that marks a block scalar.
                value=$(base64 -d <<<"$value" && echo x)
                if [[ $kind == c ]]; then
                    cmd+=("${value%x}")
                else
                    args+=("${value%x}")
                fi
                ;;
            F) container_env[$value]=$TPL ;;
            V)
                value=$(base64 -d <<<"$value")
                text=$(kube_expand "$(mark_templates "${value#*=}")")
                container_env[${value%%=*}]=${text//$'\n'/ }
                ;;
            E)
                # Flagless overlays otherwise disappear when grouped with a tokenizer.
                ((${#cmd[@]})) || echo '!INHERITED'
                is_shell "${cmd[0]:-}" || {
                    drop_multiline cmd
                    drop_multiline args
                }
                emit_context "${#cmd[@]}" "${cmd[@]+"${cmd[@]}"}" -- "${args[@]+"${args[@]}"}"
                cmd=()
                args=()
                container_env=()
                ;;
            esac
        done < <(git show "${HEAD_REF}:${file}" 2>/dev/null | "$YQ" -N -r '
            .. | select(has("image")) | select(.image == "'"$repo"':*") as $c
            | ( ($c.command // [] | map((select(test("\n")) | "c" + @base64) // "C" + .))
              + ($c.args    // [] | map((select(test("\n")) | "a" + @base64) // "A" + .))
              + ($c.env | select(tag == "!!seq") // [] | map(select(tag == "!!map" and (.name // "") != "")
                | (select(has("valueFrom")) | "F" + .name) // ("V" + (.name + "=" + (.value // "" | tostring) | @base64))))
              + ["E"] )[]
        ' - 2>/dev/null || true)
    done | sort -u
}

is_shell() {
    [[ ${1##*/} =~ ^(sh|bash|ash|dash|zsh)$ ]]
}

# Remove the elements holding a newline from the named array.
drop_multiline() {
    local -n list=$1
    local -a kept=()
    local item
    for item in "${list[@]+"${list[@]}"}"; do
        [[ $item == *$'\n'* ]] || kept+=("$item")
    done
    list=("${kept[@]+"${kept[@]}"}")
}

# Split one container's argv into prefix and flags. A shell entrypoint is read
# through what its script launches, see emit_shell.
emit_context() {
    local ncmd=$1 i token bare flag
    shift
    local -a argv=("$@") lead=()
    for ((i = 0; i < ncmd; i++)); do
        bare=$(strip_template "${argv[i]}")
        # `python -m <module>` hands every later argument to the module's
        # parser, so the module belongs to the command the flags are judged by.
        if [[ $bare == -m && ${#lead[@]} -eq 1 && ${lead[0]##*/} =~ ^python[0-9.]*$ ]] && ((i + 1 < ncmd)); then
            lead+=("${argv[i]}" "${argv[i + 1]}")
            i=$((i + 1))
            continue
        fi
        [[ $bare == -* ]] && break
        lead+=("${argv[i]}")
    done

    if [[ ${#lead[@]} -gt 0 ]] && is_shell "${lead[0]}"; then
        emit_shell "$ncmd" "${argv[@]}"
        return 0
    fi

    local joined="${lead[*]}" nflags=0
    for token in "${argv[@]}"; do
        [[ $token == "--" ]] && continue
        bare=$(strip_template "$token")
        [[ $bare == --[A-Za-z]* ]] || continue
        # Manifest args may use either --flag or --flag=value. Extract the
        # option name before its value so equals-form args are replayed too.
        flag=${bare%%=*}
        [[ $flag =~ ^--[A-Za-z][A-Za-z0-9._-]*$ ]] || continue
        printf '%s\t%s\n' "$joined" "$flag"
        nflags=$((nflags + 1))
    done
    # A container that passes no flags gives the replay nothing to check.
    ((nflags)) || return 0

    # The whole argv after the prefix, for replay_whole. Joined with \x1f
    # because values can hold spaces. A template becomes a placeholder rather
    # than nothing, so `--name={{.Name}}` keeps its value.
    local -a rest=()
    for ((i = ${#lead[@]}; i < ${#argv[@]}; i++)); do
        ((i == ncmd)) && continue # the "--" contexts_for put between command and args
        rest+=("$(sed -E 's/\{\{[^}]*\}\}/x/g' <<<"${argv[i]}")")
    done
    local IFS=$'\x1f'
    printf '!ARGV\t%s\t%s\n' "$joined" "${rest[*]-}"
}

# Expands $(NAME) in an env value from the earlier entries in container_env,
# and $$ to $, as the kubelet does. A name no earlier entry sets stays as written.
kube_expand() {
    local left=$1 out="" re='\$(\$|\(([^)]+)\))'
    while [[ $left =~ $re ]]; do
        out+=${left%%"${BASH_REMATCH[0]}"*}
        left=${left#*"${BASH_REMATCH[0]}"}
        if [[ ${BASH_REMATCH[1]} == '$' ]]; then
            out+='$'
        elif [[ -n ${container_env[${BASH_REMATCH[2]}]+set} ]]; then
            out+=${container_env[${BASH_REMATCH[2]}]}
        else
            out+=${BASH_REMATCH[0]}
        fi
    done
    printf '%s' "$out$left"
}

# --------------------------------------------------------------------------
# Inline shell launches
# --------------------------------------------------------------------------

# A template value while the script is split into words, since its text holds
# spaces. stand_in_word turns it into a value afterwards.
TPL=$'\x01'
# What sh_resolve prints for a variable nothing in the manifest sets.
UNSET=$'\x02'
# The env of the container contexts_for is reading, by name, after Kubernetes
# expands $(NAME) in it. TPL stands for a valueFrom only the pod knows.
declare -A container_env=()
# A word that is one variable reference, with an optional default.
RE_VAR='^\$\{?([A-Za-z_][A-Za-z0-9_]*|[@*])(:?-([^}]*))?\}?$'

# A shell entrypoint replays the command its script launches: an exec line, or
# a script that is a single command. Yields "!LAUNCH\t<prefix>\t<flags the
# script mentions elsewhere>" next to the usual rows for each launch, and
# "!SHELL\t<what it launches>\t<flags in the script>" when none can be read.
emit_shell() {
    local ncmd=$1 i script="" row rows other="" launched count n=0
    shift
    local -a argv=("$@") full=() positional=() words=() lcmd=()
    for ((i = 0; i < ${#argv[@]}; i++)); do
        ((i == ncmd)) || full+=("${argv[i]}")
    done
    # bash -c <script> <$0> <$1>...
    for ((i = 1; i + 1 < ${#full[@]}; i++)); do
        [[ ${full[i]} =~ ^-[A-Za-z]*c[A-Za-z]*$ ]] || continue
        script=${full[i + 1]}
        positional=("${full[@]:i+3}")
        break
    done

    while IFS= read -r row; do
        if [[ $row == O* ]]; then
            other=${row:1}
            continue
        fi
        IFS=$'\x1f' read -r -a words <<<"${row:1}"$'\x1f'
        is_shell "${words[0]}" && continue
        lcmd=("${words[0]}")
        i=1
        if [[ ${words[0]##*/} =~ ^python[0-9.]*$ && ${words[1]:-} == -m && -n ${words[2]:-} ]]; then
            lcmd+=(-m "${words[2]}")
            i=3
        elif [[ ${words[0]##*/} =~ ^(python[0-9.]*|node|perl|ruby)$ ]]; then
            # The script is the command the flags go to, as in a direct
            # `command`. Interpreter options before it are not read, so such
            # a launch is skipped.
            [[ -n ${words[1]:-} && ${words[1]} != -* ]] || continue
            lcmd+=("${words[1]}")
            i=2
        fi
        while ((i < ${#words[@]})) && [[ ${words[i]} =~ ^[a-z][a-z0-9-]*$ ]]; do
            lcmd+=("${words[i]}")
            i=$((i + 1))
        done
        rows=$(emit_context "${#lcmd[@]}" "${lcmd[@]}" -- "${words[@]:i}")
        # A launch passing no flags, such as a debug `exec sleep infinity`, is
        # not the one the script's flags go to.
        [[ -n $rows ]] || continue
        printf '%s\n!LAUNCH\t%s\t%s\n' "$rows" "${lcmd[*]}" "$other"
        n=$((n + 1))
    done < <(shell_launches "$script" "${positional[@]+"${positional[@]}"}")
    ((n)) && return 0

    # Under `set -e` a grep matching nothing would lose the row.
    launched=$(grep -oE '\bexec [A-Za-z0-9_./-]+( [a-z][a-z0-9-]+)*' <<<"$script" |
        head -1 | sed 's/^exec //' || true)
    count=$(grep -oE -- '--[A-Za-z][A-Za-z0-9._-]*' <<<"$script" | sort -u | wc -l || true)
    printf '!SHELL\t%s\t%s\n' "${launched:-}" "${count:-0}"
}

# Template actions reduced to what a render could leave. Control actions go and
# every branch is kept, so the flags of each reach the replay, except an "else"
# branch without flags: that is another value for the same slot.
# A value action becomes TPL.
mark_templates() {
    awk -v tpl="$TPL" '
        function emit(s,   k) {
            for (k = d; k > 0; k--) if (inelse[k]) { buf[k] = buf[k] s; return }
            out = out s
        }
        { text = text sep $0; sep = "\n" }
        END {
            while ((i = index(text, "{{")) > 0 && (j = index(substr(text, i + 2), "}}")) > 0) {
                emit(substr(text, 1, i - 1))
                act = substr(text, i + 2, j - 1)
                text = substr(text, i + j + 3)
                sub(/^-/, "", act); sub(/-$/, "", act)
                gsub(/^[ \t]+|[ \t]+$/, "", act)
                if (act ~ /^(if|with|range)([ \t(]|$)/) {
                    emit(" "); d++; inelse[d] = 0; buf[d] = ""
                } else if (act ~ /^else([ \t]|$)/ && d > 0) {
                    inelse[d] = 1; emit(" ")
                } else if (act == "end" && d > 0) {
                    b = buf[d]; e = inelse[d]; inelse[d] = 0; buf[d] = ""; d--
                    if (e && index(b, "--")) emit(b)
                    emit(" ")
                } else {
                    emit(tpl)
                }
            }
            emit(text)
            print out
        }' <<<"$1"
}

# "O<flags the script mentions off its launch lines>", then "L<argv>" per launch,
# words joined by \x1f, with variables and templates replaced. Arguments after
# the script are its positional parameters.
shell_launches() {
    local nl=$'\n' script line rest value text flags used found=""
    # An assignment in command position: a quoted "X=${X}" in an echo is not one.
    local re_assign='(^|[;&|(){}]|then|do|else)[[:space:]]*((export|local|readonly)[[:space:]]+)?([A-Za-z_][A-Za-z0-9_]*)=("([^"\\]|\\.)*"|'"'"'[^'"'"']*'"'"'|[^[:space:];&|]*)'
    local re_exec='^((.*[;&|])?[[:space:]]*((then|else|do)[[:space:]]+)?(eval[[:space:]]+["'"'"']?)?exec[[:space:]]+)([^-<>&[:space:]0-9].*)$'
    local re_list='^(.*[;&])[[:space:]]*[^;&<>[:space:]]'
    local -A sh_assigned=()
    local -a sh_positional=() lines=() launches=() hits=() words=() expanded=() all=()
    script=$(mark_templates "${1//"\\${nl}"/ }" | grep -vE '^[[:space:]]*#' || true)
    shift
    # Words travel one per line, so a multi-line value such as a JSON config
    # is folded onto one.
    for value; do
        value=$(mark_templates "$value")
        sh_positional+=("$(stand_in_word "${value//$'\n'/ }")")
    done
    mapfile -t lines <<<"$script"

    for line in "${lines[@]}"; do
        rest=$line
        while [[ $rest =~ $re_assign ]]; do
            value=${BASH_REMATCH[5]}
            rest=${rest#*"${BASH_REMATCH[0]}"}
            if [[ $value == \'*\' ]]; then
                value=${value:1:${#value}-2}
            elif [[ $value == \"*\" ]]; then
                value=$(sed -E 's/\\([\\"$`])/\1/g' <<<"${value:1:${#value}-2}")
            fi
            sh_assigned[${BASH_REMATCH[4]}]+=$value$'\x1e'
        done
        # The match is the last exec on the line, and the text before it can
        # hold more, as a one-line if/else does.
        hits=()
        while [[ $line =~ $re_exec ]]; do
            hits=("${BASH_REMATCH[6]}" "${hits[@]+"${hits[@]}"}")
            line=${BASH_REMATCH[2]}
        done
        launches+=("${hits[@]+"${hits[@]}"}")
    done
    # No exec: a script that is one command still launches it, and so does a
    # one-line list such as `pip install x && vllm serve ...`: its last command.
    if ((${#launches[@]} == 0)); then
        mapfile -t words < <(grep -vE '^[[:space:]]*$' <<<"$script")
        text=${words[0]:-}
        # >& and <& are redirections, not list operators.
        value=${text//">&"/">_"}
        value=${value//"<&"/"<_"}
        [[ $value =~ $re_list ]] && text=${text:${#BASH_REMATCH[1]}}
        if ((${#words[@]} == 1)) &&
            ! [[ ${words[0]} =~ ^[[:space:]]*(if|for|while|until|case)([[:space:]]|$) ]] &&
            [[ $text =~ ^[[:space:]]*[A-Za-z0-9_./-]+([[:space:]]|$) ]] &&
            ! [[ $text =~ ^[[:space:]]*(set|export|echo|cd|source|eval|test|true|false)([[:space:]]|$) ]]; then
            launches+=("$text")
        fi
    fi

    for text in "${launches[@]+"${launches[@]}"}"; do
        mapfile -t words < <(shell_words "$text")
        sh_command "${words[0]:-}" || continue
        mapfile -t expanded < <(sh_expand 0 "${words[@]+"${words[@]}"}")
        ((${#expanded[@]})) || continue
        all+=("${expanded[@]}")
        found+="L$(
            IFS=$'\x1f'
            echo "${expanded[*]}"
        )"$'\n'
    done
    flags=$(grep -oE -- '--[A-Za-z][A-Za-z0-9._-]*' <<<"$script" | sort -u || true)
    used=$(printf '%s\n' "${all[@]+"${all[@]}"}" | grep -oE -- '^--[A-Za-z][A-Za-z0-9._-]*' | sort -u || true)
    printf 'O%s\n' "$(not_in "$flags" "$used" | tr '\n' ' ' | sed 's/ $//')"
    printf '%s' "$found"
}

# The words of one line of shell, quotes and escapes removed and nothing
# expanded, up to the first operator, redirection or comment.
shell_words() {
    local LC_ALL=C s=$1 c word="" quote="" have=0 i
    for ((i = 0; i < ${#s}; i++)); do
        c=${s:i:1}
        if [[ -n $quote ]]; then
            if [[ $c == "$quote" ]]; then
                quote=""
            elif [[ $c == "\\" && $quote == '"' ]]; then
                i=$((i + 1))
                word+=${s:i:1}
            else
                word+=$c
            fi
            continue
        fi
        case $c in
        \" | \')
            quote=$c
            have=1
            ;;
        \\)
            i=$((i + 1))
            word+=${s:i:1}
            have=1
            ;;
        ' ' | $'\t')
            ((have)) && printf '%s\n' "$word"
            word=""
            have=0
            ;;
        ';' | '|' | '&')
            break
            ;;
        '<' | '>')
            # Digits right before a redirection name a file descriptor.
            [[ $word =~ ^[0-9]*$ ]] && have=0
            break
            ;;
        '#')
            ((have)) || break
            word+=$c
            ;;
        *)
            word+=$c
            have=1
            ;;
        esac
    done
    ((have)) && printf '%s\n' "$word"
    return 0
}

# A word with its templates replaced: 1 for a whole value, which most typed
# flags accept, and x inside a longer one.
stand_in_word() {
    local word=$1 re="^(--[A-Za-z][A-Za-z0-9._-]*=)${TPL}\$"
    if [[ $word == "$TPL" ]]; then
        word=1
    elif [[ $word =~ $re ]]; then
        word=${BASH_REMATCH[1]}1
    fi
    printf '%s\n' "${word//$TPL/x}"
}

# The words with variables expanded through sh_resolve. A variable nothing sets
# disappears, unless it is the value of the flag before it, which gets 1.
sh_expand() {
    local depth=$1 word prev="" name flagval
    local re_valued='^(--[A-Za-z][A-Za-z0-9._-]*=)\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?$'
    local re_inner='\$\{[^}]*\}|\$[A-Za-z_@*][A-Za-z0-9_]*'
    local -a vals=()
    shift
    for word; do
        flagval=0
        [[ $prev =~ ^--[A-Za-z][A-Za-z0-9._-]*$ ]] && flagval=1
        if [[ $word =~ $RE_VAR ]]; then
            mapfile -t vals < <(sh_resolve "$depth" "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${BASH_REMATCH[3]}" "$flagval")
            if [[ ${vals[0]:-} == "$UNSET" ]]; then
                ((flagval)) || continue
                vals=(1)
            fi
        elif [[ $word =~ $re_valued ]]; then
            name=${BASH_REMATCH[1]}
            mapfile -t vals < <(sh_resolve "$depth" "${BASH_REMATCH[2]}" "" "" 1)
            [[ -z ${vals[0]:-} || ${vals[0]} == "$UNSET" ]] && vals=(1)
            vals=("${name}${vals[0]}")
        else
            while [[ $word =~ $re_inner ]]; do
                word=${word/"${BASH_REMATCH[0]}"/x}
            done
            mapfile -t vals < <(stand_in_word "$word")
        fi
        ((${#vals[@]})) || continue
        printf '%s\n' "${vals[@]}"
        prev=${vals[-1]}
    done
    return 0
}

# True when the command word of a launch names a command the static read can
# tell: a literal, or a variable the script sets to one. An empty word, an
# option, a command substitution or an unset variable would replay the flags
# on some other binary.
sh_command() {
    local word=$1
    local -a vals=()
    [[ $word == *'`'* || $word == *"$TPL"* ]] && return 1
    [[ $word != *'$'* || $word =~ $RE_VAR ]] || return 1
    mapfile -t vals < <(sh_expand 0 "$word")
    [[ -n ${vals[0]:-} && ${vals[0]} != -* ]]
}

# The words variable $2 expands to, or UNSET. A script sets a variable in
# branches the static read cannot pick between, so values carrying flags are
# all replayed, and for a plain value the first one stands in. One the script
# leaves undecided comes from the container env, and $5 is 1 when it is a flag's
# value.
sh_resolve() {
    local depth=$1 name=$2 hasdef=$3 def=$4 flagval=${5:-0} value joined flagged=0
    local -a words=() vals=() alts=()
    local -A seen=()
    if [[ $name == [@*] ]]; then
        ((${#sh_positional[@]} == 0)) || printf '%s\n' "${sh_positional[@]}"
        return 0
    fi
    if ((depth < 4)) && [[ -n ${sh_assigned[$name]+set} ]]; then
        while IFS= read -r -d $'\x1e' value; do
            [[ $value == *\$\(* || $value == *\`* ]] && continue
            mapfile -t words < <(shell_words "$value")
            mapfile -t vals < <(sh_expand $((depth + 1)) "${words[@]+"${words[@]}"}")
            ((${#vals[@]})) || continue
            joined=$(printf '%s\n' "${vals[@]}")
            # Prefixed, since an empty key is a bad subscript.
            [[ -n ${seen[k$joined]+set} ]] && continue
            seen[k$joined]=1
            alts+=("$joined")
            [[ $'\n'$joined == *$'\n--'* ]] && flagged=1
        done <<<"${sh_assigned[$name]}"
    fi
    if ((${#alts[@]} == 0)); then
        value=${container_env[$name]:-}
        if [[ -n $value && $value != "$TPL" ]]; then
            # The quotes are gone by now: a flag's value is read as quoted, one
            # word, and anything else as unquoted, split at blanks.
            if ((flagval)); then
                words=("$value")
            else
                IFS=$' \t' read -r -a words <<<"$value"
            fi
            for value in "${words[@]+"${words[@]}"}"; do
                stand_in_word "$value"
            done
        elif [[ -n $hasdef ]]; then
            mapfile -t words < <(shell_words "$def")
            sh_expand $((depth + 1)) "${words[@]+"${words[@]}"}"
        else
            printf '%s\n' "$UNSET"
        fi
        return 0
    fi
    if ((flagged)); then
        printf '%s\n' "${alts[@]}"
    else
        printf '%s\n' "${alts[0]}"
    fi
}

# "<declared version>\t<file>" for annotations governing the image at that exact
# tag, within the given files. Both halves of the scoping matter: the file list
# confines the check to where the bump landed, and the exact repo:tag confines it
# to the node that moved, since one file can pin a repository at two tags.
#
# An unparseable file yields "!ERROR\t<file>" rather than nothing, so a blocking
# check never passes because it could not look. The query ends in an array tied
# to the matched node, not a bare $v: a lone variable reference still emits when
# the select matched nothing.
declared_versions_for() {
    local repo=$1 tag=$2 file out rc
    shift 2
    for file in "$@"; do
        rc=0
        out=$(git show "${HEAD_REF}:${file}" 2>/dev/null | "$YQ" -N -r '
            .. | select(has("annotations"))
            | select(.annotations | has("'"$VERSION_ANNOTATION"'"))
            | .annotations["'"$VERSION_ANNOTATION"'"] as $v
            | (.. | select(has("image")) | select(.image == "'"$repo"':'"$tag"'"))
            | [$v, .image] | @tsv
        ' - 2>&1) || rc=$?
        if ((rc != 0)); then
            log "yq failed on ${file} (exit ${rc}): ${out//$'\n'/ }"
            printf '!ERROR\t%s\n' "$file"
            continue
        fi
        awk -F'\t' -v f="$file" 'NF { print $1 "\t" f }' <<<"$out"
    done | sort -u
}

# Every manifest line passing a flag, marked when this diff does not touch it.
# The flag's own line is never the image line a finding is anchored to, and a
# deprecated flag is rarely confined to the files being bumped.
flag_sites() {
    local flag=$1 hit file
    [[ -z $flag ]] && return 0
    # The whole flag, not a prefix: --max-model must not list --max-model-len.
    while IFS= read -r hit; do
        [[ -z $hit ]] && continue
        file=${hit%%:*}
        if [[ $'\n'${CHANGED_FILES}$'\n' == *$'\n'"${file}"$'\n'* ]]; then
            echo "  - \`${hit}\`"
        else
            echo "  - \`${hit}\` (not in this diff)"
        fi
    done < <(git grep -n -E -- "${flag//./\\.}([^A-Za-z0-9._-]|$)" "$HEAD_REF" -- "${SCAN_PATHS[@]}" 2>/dev/null |
        sed "s|^${HEAD_REF}:||" | grep -E '\.ya?ml:' | cut -d: -f1,2 | sort -u || true)
}

# --------------------------------------------------------------------------
# Probing images
# --------------------------------------------------------------------------

# Run an image under the argv prefix its manifest uses. Always succeeds; callers
# judge by the output.
#
# The CUDA vLLM image picks its platform before it builds its parser and raises
# "Failed to infer device type" on a host without a GPU, so neither help nor
# unknown-flag errors come out. VLLM_TARGET_DEVICE=cpu skips that detection;
# other images ignore it.
#
# Python images ship most of their code uncompiled, so each fresh container
# compiles the framework again, about half of a vLLM run. The bytecode goes to a
# volume shared by the runs on one image. Not across images: Python reuses
# bytecode whose source has the same size and mtime, and two builds can match.
# Root images only: docker creates the volume owned by root, so another user
# could not write to it and would lose the bytecode the image ships as well.
#
# A Python PID 1 ignores the SIGTERM that timeout sends and docker forwards, so
# the client gets a SIGKILL 10 s later and the container is removed by name.
#
# The output reaches the job log, where a line starting with "::" or holding
# "##[" is a workflow command, so both are broken up.
run_under() {
    local image=$1 prefix=$2 secs=$3
    shift 3
    local container="flagdrift-$$-$RANDOM" user
    local -a argv=(run --rm --name "$container" --network=none -e VLLM_TARGET_DEVICE=cpu)
    user=$("$ENGINE" image inspect --format '{{.Config.User}}' "$image" 2>/dev/null || true)
    user=${user%%:*}
    if [[ -z $user || $user == root || $user == 0 ]]; then
        local pycache
        pycache="flagdrift-pyc-$$-$(cksum <<<"$image" | cut -d' ' -f1)"
        argv+=(-e PYTHONPYCACHEPREFIX=/flagdrift-pycache -v "${pycache}:/flagdrift-pycache")
    fi
    if [[ -n $prefix ]]; then
        local -a pre
        read -r -a pre <<<"$prefix"
        argv+=(--entrypoint "${pre[0]}" "$image" "${pre[@]:1}" "$@")
    else
        argv+=("$image" "$@")
    fi
    timeout -k 10 "$secs" "$ENGINE" "${argv[@]}" 2>&1 |
        sed -E 's/^([[:space:]]*)::/\1: :/; s/##\[/## [/g' || true
    "$ENGINE" rm -f "$container" >/dev/null 2>&1 || true
}

# Flags the image documents in --help. Never fails: a binary that ignores --help
# and starts serving is killed by the timeout, and unmatched help leaves the
# greps empty - under `set -e` either would abort the run at the call site.
help_flags() {
    local out=""
    out=$(run_under "$1" "$2" 30 --help) || true
    listed_flags "$out"
}

# Flags a help text lists on their own lines. pflag and argparse indent them by
# at most six spaces and wrap descriptions deeper, and two spaces separate the
# option names from the description, which can mention other flags.
listed_flags() {
    grep -E '^[[:space:]]{1,8}-' <<<"$1" | sed -E 's/^[[:space:]]+//; s/  .*//' |
        grep -oE -- '--[A-Za-z][A-Za-z0-9._-]*' | sort -u || true
}

# True when a parser error in $1 names flag $2 as the unknown one: pflag
# ("unknown flag: --x"), Go's flag package ("flag provided but not defined:
# -x"), getopt ("unrecognized option '--x'"), click ("No such option '--x'"), and
# argparse when it is the first unknown flag.
names_flag() {
    local name=${2#--}
    name=${name//./\\.}
    grep -qE "(unknown flag|unknown option|flag provided but not defined|unrecognized arguments?|unrecognized option|[Nn]o such option):? *['\"]?-{1,2}${name}(['\"[:space:]=]|$)" <<<"$1"
}

# The error line when the prefix itself is gone from the image: a module that
# `python -m` cannot find or cannot run, or an executable that is not there. A
# module missing further down, while the one we run imports, is a broken image
# rather than a moved entrypoint, so only the module, one of its parents or its
# __main__ counts.
missing_entrypoint() {
    local prefix=$1 out=$2 mod line
    local -a pre
    read -r -a pre <<<"$prefix"
    [[ ${#pre[@]} -eq 0 ]] && return 1
    if [[ ${#pre[@]} -ge 3 && ${pre[1]} == -m ]]; then
        line=$(grep -m1 -E "No module named '?[A-Za-z0-9_.]+" <<<"$out" || true)
        mod=$(grep -oE "No module named '?[A-Za-z0-9_.]+" <<<"$line" | sed -E "s/^No module named '?//" || true)
        if [[ -n $mod && ( ${pre[2]} == "$mod" || ${pre[2]} == "$mod".* || $mod == "${pre[2]}.__main__" ) ]]; then
            echo "$line"
            return 0
        fi
    fi
    # docker says "executable file not found" for a name and "stat ...: no such
    # file" for a path, podman "executable file `...` not found" for both.
    line=$(grep -m1 -E 'executable file.*not found|exec: "[^"]*": stat .*no such file' <<<"$out" |
        grep -F -- "${pre[0]}" || true)
    [[ -n $line ]] && echo "$line" && return 0
    return 1
}

# Make an image available to replay on. A held image is reused; anything else
# replaces it, and an image this run did not pull is never deleted.
ensure_image() {
    local image=$1 out
    if [[ $image == "$HELD" ]] && "$ENGINE" image inspect "$image" >/dev/null 2>&1; then
        return 0
    fi
    release_image
    if "$ENGINE" image inspect "$image" >/dev/null 2>&1; then
        HELD=$image
        return 0
    fi
    if ! out=$("$ENGINE" pull -q "$image" 2>&1); then
        log "pull of ${image} failed: ${out//$'\n'/ }"
        return 1
    fi
    HELD=$image
    HELD_OURS=1
}

release_image() {
    if [[ $HELD_OURS == 1 ]]; then
        "$ENGINE" rmi -f "$HELD" >/dev/null 2>&1 || true
    fi
    HELD=""
    HELD_OURS=0
    # The bytecode volumes of run_under go with the image they were built on. A
    # container a signal left running still holds its volume, so it goes first.
    local id volume
    while read -r id; do
        "$ENGINE" rm -f "$id" >/dev/null 2>&1 || true
    done < <("$ENGINE" ps -aq --filter "name=flagdrift-$$-" 2>/dev/null || true)
    while read -r volume; do
        "$ENGINE" volume rm -f "$volume" >/dev/null 2>&1 || true
    done < <("$ENGINE" volume ls -q --filter "name=flagdrift-pyc-$$-" 2>/dev/null || true)
}

# "present", "missing" or "unknown". Only an explicit not-found counts as
# missing: auth, throttling and network failures exit the same way as a deleted
# tag, and calling those missing would block a pull request over a DNS blip.
tag_status() {
    local image=$1 out="" attempt delay
    for attempt in 1 2 3; do
        if out=$("$ENGINE" manifest inspect "$image" 2>&1); then
            echo "present"
            return
        fi
        # docker prints "no such manifest" for a missing tag and for some 401s
        # alike, as quay answers for a repository that does not exist. Only its
        # debug log keeps the registry's own answer.
        if grep -qi 'no such manifest' <<<"$out"; then
            out=$("$ENGINE" -D manifest inspect "$image" 2>&1 | grep -i 'continuing on error') || true
        fi
        if grep -qiE 'manifest unknown|not found|MANIFEST_UNKNOWN|404' <<<"$out"; then
            echo "missing"
            return
        fi
        delay=$((attempt * 3))
        log "registry lookup for ${image} failed (attempt ${attempt}/3):"
        log "  ${out//$'\n'/ }"
        [[ $attempt -lt 3 ]] && log "  retrying in ${delay}s" && sleep "$delay"
    done
    echo "unknown"
}

# "ok", "rejected", "unknown", or "deprecated|<the parser's own message>".
#
# Trailing --help usually makes the binary print usage and exit, but a
# value-taking flag swallows it and boots the server. That is fine: unknown-flag
# errors and deprecation notices are emitted while parsing, so the timeout only
# bounds the wait. A container that dies before parsing prints no verdict, which
# would otherwise read as "flag accepted".
probe() {
    local image=$1 prefix=$2 flag=$3 out
    out=$(run_under "$image" "$prefix" 15 "$flag" --help) || true
    if grep -qE 'fatal error: newosproc|runtime: failed to create|cannot connect to the Docker daemon|OCI runtime|no such image|error creating container' <<<"$out"; then
        echo "unknown"
        return
    fi
    if names_flag "$out" "$flag"; then
        echo "rejected"
    elif grep -qE "[Ff]lag ${flag} has been deprecated" <<<"$out"; then
        echo "deprecated|$(grep -oE "[Ff]lag ${flag} has been deprecated.*" <<<"$out" | head -1)"
    else
        echo "ok"
    fi
}

# --------------------------------------------------------------------------
# Reporting to GitHub
#
# Annotations need no token, which keeps them working for pull requests from
# forks. They go to fd 3 (the real stdout) so they stay out of the job summary,
# and out of the stdout of any function whose output is being captured.
# --------------------------------------------------------------------------

log() {
    echo "$*" >&3
}

# Workflow commands are single-line, so newlines travel as %0A. Percent is
# escaped first or it would mangle the escapes that follow.
escape_annotation() {
    local s=${1//'%'/%25}
    s=${s//$'\r'/%0D}
    printf '%s' "${s//$'\n'/%0A}"
}

annotate() {
    [[ -n ${GITHUB_ACTIONS:-} ]] || return 0
    local level=$1 image=$2 message=$3 file line
    message=$(escape_annotation "$message")
    while IFS=: read -r file line _; do
        [[ $file =~ \.ya?ml$ ]] || continue
        echo "::${level} file=${file},line=${line},title=Image CLI flag drift::${message}" >&3
    done < <(git grep -n -F -- "$image" "$HEAD_REF" -- "${SCAN_PATHS[@]}" |
        sed "s|^${HEAD_REF}:||" || true)
}

# Same, pinned to the first line of one file matching a pattern.
annotate_line() {
    [[ -n ${GITHUB_ACTIONS:-} ]] || return 0
    local level=$1 file=$2 pattern=$3 message=$4 line
    message=$(escape_annotation "$message")
    line=$(git show "${HEAD_REF}:${file}" 2>/dev/null | grep -n -F -m1 -- "$pattern" | cut -d: -f1)
    echo "::${level} file=${file},line=${line:-1},title=Image CLI flag drift::${message}" >&3
}

# flag_sites flattened into an annotation body, so the reviewer never has to
# open the job log to find out which lines to edit.
flag_sites_inline() {
    local sites
    sites=$(flag_sites "$1" | sed 's/^  - /- /; s/`//g')
    [[ -z $sites ]] && return 0
    printf '\n\nPassed at:\n%s' "$sites"
}

# --------------------------------------------------------------------------
# Checking one bumped image
# --------------------------------------------------------------------------

check_image() {
    local repo=$1 old_tag=$2 new_tag=$3 files=$4
    local image label_new label_old
    image=$(image_ref "$repo" "$new_tag")
    label_new=$(version_label "$new_tag")
    label_old=$(version_label "$old_tag")

    echo "### ${repo}"
    echo
    echo "\`${label_old:-not referenced before}\` -> \`${label_new}\`"
    echo

    # Reads only the manifests, so it runs before the registry is consulted.
    # Ordering it after would let an outage skip a required, fail-closed check
    # that never needed the network.
    local declared file
    # shellcheck disable=SC2086 # files is a deliberately word-split list
    while IFS=$'\t' read -r declared file; do
        if [[ $declared == "!ERROR" ]]; then
            echo "- **FAIL**: could not parse \`${file}\`, so its" \
                "\`${VERSION_ANNOTATION}\` could not be checked against \`${label_new}\`." \
                "See the job log."
            annotate_line error "$file" "image:" \
                "this file pins ${label_new} but could not be parsed, so its ${VERSION_ANNOTATION} was never checked"
            blocking=$((blocking + 1))
            continue
        fi
        [[ ${declared#v} == "${label_new#v}" ]] && continue
        echo "- **FAIL**: \`${VERSION_ANNOTATION}: ${declared}\` in \`${file}\` no longer matches" \
            "\`${label_new}\`, so version-gated migrations keyed on it stay dormant"
        annotate_line error "$file" "$VERSION_ANNOTATION" \
            "still declares ${declared} while the image moved to ${label_new}, so version-gated migrations keyed on this annotation stay dormant"
        blocking=$((blocking + 1))
    done < <(declared_versions_for "$repo" "$new_tag" $files)

    local qimage lookup
    qimage=$(qualify "$image")
    lookup=$(tag_status "$qimage")
    case $lookup in
    missing)
        echo "- **FAIL**: tag \`${label_new}\` does not exist in the registry"
        echo
        annotate error "$image" "tag ${label_new} does not exist in the registry"
        blocking=$((blocking + 1))
        return
        ;;
    unknown)
        echo "- **SKIPPED**: registry lookup for \`${label_new}\` failed after 3 attempts;" \
            "its flags were not replayed. See the job log for the errors."
        echo
        annotate warning "$image" "registry lookup failed after 3 attempts, so ${label_new} was not verified"
        advisory=$((advisory + 1))
        return
        ;;
    esac

    local -a contexts=() argvs=() all=()
    # shellcheck disable=SC2086 # files is a deliberately word-split list
    mapfile -t all < <(contexts_for "$repo" $files)

    local shell_wrapped=0 launched="" unchecked=0 row rest via_shell="" mentioned="" inherited=0
    for row in "${all[@]+"${all[@]}"}"; do
        if [[ $row == '!INHERITED' ]]; then
            inherited=1
        elif [[ $row == '!SHELL'* ]]; then
            shell_wrapped=1
            rest=${row#*$'\t'}
            [[ -z $launched ]] && launched=${rest%%$'\t'*}
            ((${rest##*$'\t'} > unchecked)) && unchecked=${rest##*$'\t'}
        elif [[ $row == '!LAUNCH'* ]]; then
            rest=${row#*$'\t'}
            via_shell+=${rest%%$'\t'*}$'\n'
            mentioned+=${rest#*$'\t'}' '
        elif [[ $row == '!ARGV'* ]]; then
            argvs+=("${row#*$'\t'}")
        else
            contexts+=("$row")
        fi
    done

    # Permanent rather than transient, so it shows on every bump of these
    # images - which is the honest signal: those flags are verified by nothing.
    if [[ $shell_wrapped -eq 1 ]]; then
        echo "- **SKIPPED**: the manifests launch this image through an inline shell" \
            "script${launched:+, which runs \`${launched}\`}, so the container entrypoint" \
            "is a shell rather than the binary and its" \
            "${unchecked:+${unchecked} }flag(s) were not replayed"
        advisory=$((advisory + 1))
    fi
    if [[ -n $via_shell ]]; then
        local p
        while IFS= read -r p; do
            [[ -n $p ]] && echo "- \`${p}\` runs from an inline shell script: its flags were read from the" \
                "launch line and the variables the script or its env sets, with a stand-in value where a template or an unset variable decides one"
        done < <(sort -u <<<"$via_shell")
        # Flags a script names off its launch line, say in a version probe or a
        # guard, and that no launch passes.
        # shellcheck disable=SC2016 # backticks for the summary's Markdown
        mentioned=$(not_in "$(tr ' ' '\n' <<<"$mentioned" | sed '/^$/d' | sort -u)" \
            "$(printf '%s\n' "${contexts[@]+"${contexts[@]}"}" | cut -f2 | sort -u)" |
            sed '/^$/d; s/.*/`&`/' | paste -sd, - | sed 's/,/, /g')
        [[ -n $mentioned ]] && echo "- note: the scripts also mention ${mentioned} outside a launch, so those were not replayed"
    fi

    # Image-only overrides inherit the serve command. The tokenizer uses
    # `vllm launch render`, which never selects the Rust frontend.
    local rust=0
    case $(qualify "$repo") in
    docker.io/vllm/vllm-openai | docker.io/vllm/vllm-openai-* | docker.io/vllm/vllm-omni)
        if ((inherited || shell_wrapped)) || [[ $(printf '%s\n' "${contexts[@]+"${contexts[@]}"}" | cut -f1 | sort -u) != "vllm launch render" ]]; then
            rust=1
        fi
        ;;
    esac
    if [[ ${#contexts[@]} -eq 0 && $rust == 0 ]]; then
        [[ $shell_wrapped -eq 0 ]] &&
            echo "- note: the manifests pass no CLI flags to this image"
        echo
        return
    fi

    local qrun=$qimage stand_in sref
    stand_in=${STAND_IN[$(qualify "$repo")]:-}
    sref="${stand_in}:${new_tag%%@*}"
    if [[ -n $stand_in && $new_tag != @* ]]; then
        case $(tag_status "$sref") in
        present)
            qrun=$sref
            echo "- replayed on \`${qrun#docker.io/}\`, a smaller build of the same release"
            ;;
        missing)
            echo "- note: \`${sref#docker.io/}\` does not exist, so the replay pulls the full image"
            ;;
        *)
            # The full image is several times larger and comes from the same registry.
            echo "- **SKIPPED**: registry lookup for \`${sref#docker.io/}\` failed after 3 attempts;" \
                "flags not replayed. See the job log for the errors."
            echo
            annotate warning "$image" "registry lookup for ${sref#docker.io/} failed after 3 attempts, so the flags passed to ${label_new} were not replayed"
            advisory=$((advisory + 1))
            return
            ;;
        esac
    fi

    if ! ensure_image "$qrun"; then
        echo "- **SKIPPED**: could not pull \`${qrun#docker.io/}\`; flags not replayed. See the job log."
        echo
        annotate warning "$image" "could not pull ${qrun#docker.io/}, so the flags passed to ${label_new} were not replayed"
        advisory=$((advisory + 1))
        return
    fi

    if ((rust)); then
        replay_vllm_rust
        if [[ ${#contexts[@]} -eq 0 ]]; then
            echo
            return
        fi
    fi

    # The old image serves the --help comparison of replay_each and confirms a
    # missing command in replay_prefix, so it is pulled on first use and deleted
    # with this bump. Like is compared with like: the old stand-in for a bump
    # replayed on one.
    local qold="" old_state=none
    if [[ -n $old_tag ]]; then
        qold=$(qualify "$(image_ref "$repo" "$old_tag")")
        if [[ $qrun != "$qimage" && $old_tag != @* ]]; then
            qold="${stand_in}:${old_tag%%@*}"
        fi
        old_state=pending
    fi

    # One pass per argv prefix: flags are only comparable within the command
    # they are passed to, so each gets its own listing, control and verdicts.
    local prefix
    while IFS= read -r prefix; do
        replay_prefix "$prefix"
    done < <(printf '%s\n' "${contexts[@]}" | cut -f1 | sort -u)
    if [[ $old_state == pulled && $qold != "$HELD" ]]; then
        "$ENGINE" rmi -f "$qold" >/dev/null 2>&1 || true
    fi
    echo
}

# A bump can touch just one overlay. Include launches from unchanged presets
# too, and detect a partial read before deduplicating options in the probe.
replay_vllm_rust() {
    local file count rows result line complete=0
    local -a launches=() parsed=()
    while IFS=: read -r file count; do
        rows=$(contexts_for '*' "$file")
        mapfile -t parsed < <(awk -F'\t' '$1 == "!ARGV" && $2 == "vllm serve" {print $3}' <<<"$rows")
        if [[ ${#parsed[@]} != "$count" ]]; then
            echo "- UNVERIFIED: could not read every vllm serve launch in \`$file\`"
            advisory=$((advisory + 1))
        fi
        launches+=("${parsed[@]+"${parsed[@]}"}")
    done < <(git grep -c 'exec vllm serve' "$HEAD_REF" -- config/llmisvcconfig | cut -d: -f2-)
    if [[ ${#launches[@]} == 0 ]]; then
        echo "- UNVERIFIED: no vllm serve presets found for the vllm-rs probe"
        advisory=$((advisory + 1))
        return
    fi
    [[ ${repo##*/} == vllm-omni ]] && launches+=(--omni)
    result=$(run_under "$qrun" python3 "$REPLAY_TIMEOUT" -c "$(<"$HACK_DIR/probe-vllm-rust.py")" \
        "$(<"$HACK_DIR/../pkg/controller/v1alpha2/llmisvc/testdata/vllm-rust-frontend.json")" "${launches[@]}")
    while IFS= read -r line; do
        case "$line" in
        "FAIL "*)
            echo "- **FAIL**: ${line#FAIL }"
            annotate error "$image" "${line#FAIL }"
            blocking=$((blocking + 1))
            ;;
        "UNVERIFIED "*)
            echo "- $line"
            annotate warning "$image" "$line"
            advisory=$((advisory + 1))
            ;;
        "SKIPPED "* | "DONE "*)
            echo "- ${line#DONE }"
            complete=1
            ;;
        *) log "$line" ;;
        esac
    done <<<"$result"
    if (( ! complete )); then
        echo "- UNVERIFIED: vllm-rs probe did not finish. See the job log."
        annotate warning "$image" "vllm-rs probe did not finish"
        advisory=$((advisory + 1))
    fi
}

# Replay every flag belonging to one argv prefix. Reads contexts, argvs, qrun,
# qold and the labels from check_image's scope.
replay_prefix() {
    local prefix=$1
    local -a flags=()
    mapfile -t flags < <(printf '%s\n' "${contexts[@]}" |
        awk -F'\t' -v p="$prefix" '$1 == p {print $2}' | sort -u)
    [[ ${#flags[@]} -eq 0 ]] && return 0

    local label="entrypoint"
    [[ -n $prefix ]] && label="\`${prefix}\`"

    # The control: a parser that stops at the first unknown flag names the
    # canary, argparse prints help without naming it. --help=all rather than
    # --help because vLLM lists every flag only under it; plain argparse rejects
    # it, which still prints the usage line. Output with neither means the
    # binary never parsed anything, and calling its flags accepted would be
    # worse than reporting nothing.
    local control missing cmp old_control
    control=$(run_under "$qrun" "$prefix" "$REPLAY_TIMEOUT" "$CANARY" --help=all)
    if names_flag "$control" "$CANARY"; then
        replay_each "$prefix"
        stand_in_caveat "$prefix"
    elif grep -qiE '^usage:' <<<"$control"; then
        replay_whole "$prefix" "$control"
        stand_in_caveat "$prefix"
    elif missing=$(missing_entrypoint "$prefix" "$control"); then
        # A stand-in lays out its interpreters differently (the CPU vLLM image
        # has /opt/venv/bin/python, the CUDA one only python3), so an executable
        # missing there settles nothing. A missing module does: both builds ship
        # the same Python package. Only a command the old image had blocks: one
        # it lacked as well may come from a volume, and an old image that cannot
        # be pulled would turn a registry failure into a block.
        if [[ $qrun != "$qimage" && $missing != *"No module named"* ]]; then
            echo "- UNVERIFIED: ${label} is missing from the stand-in \`${qrun#docker.io/}\` (\`${missing}\`), so its flags were not replayed"
            annotate warning "$image" "${prefix} is missing from the stand-in ${qrun#docker.io/}, so the flags passed to ${label_new} were not replayed"
            advisory=$((advisory + 1))
        elif ! ensure_old; then
            cmp="there is no earlier tag to compare with"
            [[ -n $label_old ]] && cmp="\`${label_old}\` could not be pulled to compare with"
            echo "- UNVERIFIED: ${label} is missing from \`${label_new}\` (\`${missing}\`) and ${cmp}, so its ${#flags[@]} flag(s) were not replayed"
            annotate warning "$image" "${prefix} is missing from ${label_new} and the old image could not be checked, so the flags passed to it were not replayed"
            advisory=$((advisory + 1))
        else
            old_control=$(run_under "$qold" "$prefix" "$REPLAY_TIMEOUT" "$CANARY" --help=all)
            if missing_entrypoint "$prefix" "$old_control" >/dev/null; then
                echo "- **SKIPPED**: ${label} does not start on \`${label_old}\` either, so this bump did not remove it; its ${#flags[@]} flag(s) were not replayed: \`${missing}\`"
                annotate warning "$image" "${prefix} does not start on ${label_old} either, so the flags passed to it were not replayed: ${missing}"
                advisory=$((advisory + 1))
            else
                # A missing command fails within a second, so an old image that
                # timed out or broke without saying so most likely had it. A
                # flake then blocks until a re-run, where a warning would let
                # a removal through.
                if ! names_flag "$old_control" "$CANARY" && ! grep -qiE '^usage:' <<<"$old_control"; then
                    log "no usage output from ${qold} under '${prefix}' either, re-run the job if it was a flake; last lines:"
                    log "$(tail -n 5 <<<"$old_control")"
                fi
                echo "- **FAIL**: ${label} is gone from \`${label_new}\`, so no container running it starts: \`${missing}\`"
                annotate error "$image" "${label_new} no longer has ${prefix}: ${missing}"
                blocking=$((blocking + 1))
            fi
        fi
    else
        echo "- **SKIPPED**: ${label} produced no usage output here, so its"
        echo "  ${#flags[@]} flag(s) were not replayed. See the job log."
        log "no usage output from ${qrun} under '${prefix:-default entrypoint}', last lines:"
        log "$(tail -n 5 <<<"$control")"
        annotate warning "$image" "could not run ${label_new} to replay the flags passed to ${prefix:-its entrypoint}"
        advisory=$((advisory + 1))
    fi
    return 0
}

# Shared by both replays. Reads and updates the caller's findings and counters.
report_rejected() {
    local flag=$1
    findings+=("- **REJECTED** \`${flag}\` - ${label} does not know this flag, so the container will not start with the arguments we render")
    mapfile -t -O "${#findings[@]}" findings < <(flag_sites "$flag")
    n_rejected=$((n_rejected + 1))
    if [[ $REPLAY_BLOCKING == 1 ]]; then
        annotate error "$image" "${label_new} rejects ${flag} under ${prefix:-its entrypoint}$(flag_sites_inline "$flag")"
        blocking=$((blocking + 1))
    else
        annotate warning "$image" "${label_new} rejects ${flag} under ${prefix:-its entrypoint}$(flag_sites_inline "$flag")"
        advisory=$((advisory + 1))
    fi
}

# vLLM's parser reads --a_b as --a-b and --a.key as --a, and names them that way
# when it rejects them.
vllm_spelling() {
    local name=${1%%.*}
    echo "${name//_/-}"
}

# Remove flag $1, in either spelling, and a separate value after it from the
# caller's run_args, and set the caller's dropped to the name as written.
drop_flag() {
    local want=$1 i tok name
    local -a kept=()
    dropped=""
    for ((i = 0; i < ${#run_args[@]}; i++)); do
        tok=${run_args[i]}
        name=${tok%%=*}
        if [[ -z $dropped && ( $name == "$want" || $(vllm_spelling "$name") == "$want" ) ]]; then
            dropped=$name
            if [[ $tok != *=* && $((i + 1)) -lt ${#run_args[@]} && ${run_args[i + 1]} != -* ]]; then
                i=$((i + 1))
            fi
            continue
        fi
        kept+=("$tok")
    done
    [[ -n $dropped ]] || return 1
    run_args=("${kept[@]+"${kept[@]}"}")
}

# The stand-in has interpreters the real image may lack (the CUDA vLLM image has
# no `python`), so a command run through one only proved that it starts there.
# Summary only: it names no flag, and annotations are capped per step.
stand_in_caveat() {
    local -a pre
    read -r -a pre <<<"$1"
    [[ $qrun != "$qimage" && ${pre[0]:-} =~ (^|/)python[0-9.]*$ ]] || return 0
    echo "- UNVERIFIED: ${label} only ran on the stand-in, and \`${repo}\` may have no \`${pre[0]}\`, so whether the container starts on \`${label_new}\` was not checked"
    advisory=$((advisory + 1))
}

# The old image, pulled on first use. Reads and sets check_image's old_state.
ensure_old() {
    local out
    if [[ $old_state == pending ]]; then
        if "$ENGINE" image inspect "$qold" >/dev/null 2>&1; then
            old_state=present
        elif out=$("$ENGINE" pull -q "$qold" 2>&1); then
            old_state=pulled
        else
            log "could not pull ${qold}: ${out//$'\n'/ }"
            old_state=failed
        fi
    fi
    [[ $old_state == present || $old_state == pulled ]]
}

# One `--flag --help` probe per flag, for parsers that fail on the first unknown
# flag before they act on --help.
replay_each() {
    local prefix=$1

    # pflag's MarkDeprecated also sets Hidden and FlagUsages cannot render
    # hidden flags, so --help under-reports what the binary accepts - which is
    # why it is cross-referenced with the replay rather than trusted alone. An
    # empty listing means "could not read it", so the diff needs both sides.
    local new_help old_help="" gone="" added=""
    new_help=$(help_flags "$qrun" "$prefix")
    if ensure_old; then
        old_help=$(help_flags "$qold" "$prefix")
    fi
    if [[ -n $old_help && -n $new_help ]]; then
        gone=$(not_in "$old_help" "$new_help" | tr '\n' ' ')
        added=$(not_in "$new_help" "$old_help" | tr '\n' ' ')
    elif [[ $old_state == present || $old_state == pulled ]]; then
        log "no usage listing from ${qold} or ${qrun} under '${prefix:-default entrypoint}'; skipping the --help comparison"
    fi

    local flag verdict ok=0 n_rejected=0 n_deprecated=0 n_undocumented=0 n_unknown=0
    local -a findings=()
    for flag in "${flags[@]}"; do
        [[ -z $flag ]] && continue
        verdict=$(probe "$qrun" "$prefix" "$flag")
        case ${verdict%%|*} in
        rejected)
            report_rejected "$flag"
            ;;
        deprecated)
            findings+=("- DEPRECATED \`${flag}\` - ${verdict#*|}")
            mapfile -t -O "${#findings[@]}" findings < <(flag_sites "$flag")
            n_deprecated=$((n_deprecated + 1))
            annotate warning "$image" "${verdict#*|}$(flag_sites_inline "$flag")"
            advisory=$((advisory + 1))
            ;;
        unknown)
            findings+=("- UNVERIFIED \`${flag}\` - the probe container failed before parsing arguments")
            n_unknown=$((n_unknown + 1))
            advisory=$((advisory + 1))
            ;;
        *)
            ok=$((ok + 1))
            # Accepted, but undocumented and with no deprecation notice - the
            # one drift the replay alone cannot see.
            if [[ " ${gone} " == *" ${flag} "* ]]; then
                findings+=("- UNDOCUMENTED \`${flag}\` - dropped from \`--help\` in ${label_new} but still accepted")
                mapfile -t -O "${#findings[@]}" findings < <(flag_sites "$flag")
                n_undocumented=$((n_undocumented + 1))
                annotate warning "$image" "${flag} is gone from --help in ${label_new} but still accepted; likely on its way out$(flag_sites_inline "$flag")"
                advisory=$((advisory + 1))
            fi
            ;;
        esac
    done

    local tally="${ok} ok"
    ((n_rejected)) && tally+=", ${n_rejected} rejected"
    ((n_deprecated)) && tally+=", ${n_deprecated} deprecated"
    ((n_undocumented)) && tally+=", ${n_undocumented} undocumented"
    ((n_unknown)) && tally+=", ${n_unknown} unverified"
    echo "- ${label}: replayed ${#flags[@]} flag(s): ${tally}"
    [[ ${#findings[@]} -gt 0 ]] && printf '%s\n' "${findings[@]}"
    [[ -n ${added// /} ]] && echo "- new in \`--help\` for ${label}: ${added}"
    return 0
}

# For argparse, which prints --help and exits before it looks for unknown flags,
# so a `--flag --help` probe passes every flag on it. Each container's whole argv
# runs once with the canary added instead: argparse then names every flag it
# does not know in one "unrecognized arguments" line, and the canary in that
# line proves parsing got that far. The canary also keeps the server from
# starting.
#
# The help listing covers what the run cannot see. argparse accepts any
# unambiguous prefix of a flag, so a retired --foo still parses while --foo-bar
# exists. And an error earlier in the parse, such as a bad value, stops it
# before the unknown-flag check.
replay_whole() {
    local prefix=$1 control=$2 listed row argv out line tok name alt placed reached attempt why dropped runs=0
    listed=$(listed_flags "$control")
    if [[ -z $listed ]]; then
        listed=$(listed_flags "$(run_under "$qrun" "$prefix" "$REPLAY_TIMEOUT" --help)")
    fi

    local -A verdict=()
    local -a run_args=() with=() stopped=() valued=() notes=()
    for row in "${argvs[@]+"${argvs[@]}"}"; do
        [[ ${row%%$'\t'*} == "$prefix" ]] || continue
        argv=${row#*$'\t'}
        run_args=()
        # The extra separator keeps a trailing empty argument, which read drops.
        [[ -n $argv ]] && IFS=$'\x1f' read -r -a run_args <<<"${argv}"$'\x1f'
        # A value the parser rejects, such as a GPU-only one on the CPU stand-in,
        # stops it before the unknown-flag check. The error names the argument,
        # so the parser knows the flag, and the run is repeated without it.
        for attempt in 1 2 3; do
            # Before any "--": everything after it is positional.
            with=()
            placed=0
            for tok in "${run_args[@]+"${run_args[@]}"}"; do
                if [[ $tok == -- && $placed -eq 0 ]]; then
                    with+=("$CANARY")
                    placed=1
                fi
                with+=("$tok")
            done
            ((placed)) || with+=("$CANARY")

            runs=$((runs + 1))
            out=$(run_under "$qrun" "$prefix" "$REPLAY_TIMEOUT" "${with[@]}")
            # Warnings, not the help text: those lines are indented.
            mapfile -t -O "${#notes[@]}" notes < <(grep -iE 'deprecat|will be removed' <<<"$out" |
                grep -vE '^[[:space:]]' | sed -E 's/^[^ ]*\.py:[0-9]+: //; s/^.*\] //' || true)
            line=$(grep -oE 'unrecognized arguments: .*' <<<"$out" | tail -n 1 || true)
            line=" ${line#unrecognized arguments: } "
            reached=0
            [[ $line == *" $CANARY "* ]] && reached=1
            ((reached)) && break
            why=$(grep -E '[Ee]rror:' <<<"$out" | tail -n 1 || true)
            name=$(grep -oE 'error: argument --[A-Za-z][A-Za-z0-9._-]*' <<<"$why" | sed 's/^error: argument //' || true)
            if ((attempt == 3)) || [[ -z $name ]] || ! drop_flag "$name"; then
                stopped+=("$why")
                break
            fi
            verdict[$dropped]=accepted
            valued+=("$dropped"$'\t'"$why")
        done
        for tok in "${run_args[@]+"${run_args[@]}"}"; do
            name=${tok%%=*}
            [[ $name =~ ^--[A-Za-z][A-Za-z0-9._-]*$ ]] || continue
            alt=$(vllm_spelling "$name")
            if ((reached == 0)); then
                verdict[$name]=${verdict[$name]:-unconfirmed}
            elif [[ $line == *" $name "* || $line == *" $name="* || $line == *" $alt "* || $line == *" $alt="* ]]; then
                verdict[$name]=rejected
            elif [[ ${verdict[$name]:-} != rejected ]]; then
                verdict[$name]=accepted
            fi
        done
    done

    local flag n_rejected=0 ok=0 n_unlisted=0 n_listed=0 n_unknown=0
    local -a findings=()
    for flag in "${flags[@]}"; do
        [[ -z $flag ]] && continue
        alt=$(vllm_spelling "$flag")
        if [[ ${verdict[$flag]:-} == rejected ]]; then
            report_rejected "$flag"
        elif [[ -n $listed ]] && ! grep -qxF -e "$flag" -e "$alt" <<<"$listed"; then
            findings+=("- UNLISTED \`${flag}\` - not in the \`--help\` of ${label}: either hidden, or argparse took it as the prefix of a longer flag")
            mapfile -t -O "${#findings[@]}" findings < <(flag_sites "$flag")
            n_unlisted=$((n_unlisted + 1))
            annotate warning "$image" "${flag} is not in the --help of ${label_new}; argparse may be reading it as the prefix of a longer flag$(flag_sites_inline "$flag")"
            advisory=$((advisory + 1))
        elif [[ ${verdict[$flag]:-} == accepted ]]; then
            ok=$((ok + 1))
        elif [[ -n $listed ]]; then
            n_listed=$((n_listed + 1))
        else
            n_unknown=$((n_unknown + 1))
        fi
    done

    for why in "${valued[@]+"${valued[@]}"}"; do
        findings+=("- UNVERIFIED \`${why%%$'\t'*}\` - ${label} rejects its value here, so the other flags ran without it: \`${why#*$'\t'}\`")
        annotate warning "$image" "${label_new} rejects the value of ${why%%$'\t'*} under ${prefix:-its entrypoint} on ${qrun#docker.io/}: ${why#*$'\t'}"
        advisory=$((advisory + 1))
    done
    for why in "${stopped[@]+"${stopped[@]}"}"; do
        findings+=("- UNVERIFIED - a run of ${label} stopped before its unknown-flag check${why:+: \`${why}\`}")
        annotate warning "$image" "a run of ${label_new} under ${prefix:-its entrypoint} stopped before its unknown-flag check${why:+: ${why}}"
        advisory=$((advisory + 1))
    done
    # Summary only: these name no flag to anchor on, and annotations are capped
    # per step, so they would crowd out the findings that do.
    while IFS= read -r why; do
        [[ -z $why ]] && continue
        findings+=("- DEPRECATED - ${why}")
        advisory=$((advisory + 1))
    done < <(printf '%s\n' "${notes[@]+"${notes[@]}"}" | sort -u | head -n 5)

    local tally="${ok} ok"
    ((n_rejected)) && tally+=", ${n_rejected} rejected"
    ((n_unlisted)) && tally+=", ${n_unlisted} unlisted"
    ((n_listed)) && tally+=", ${n_listed} only checked against --help"
    ((n_unknown)) && tally+=", ${n_unknown} unverified"
    echo "- ${label}: replayed ${#flags[@]} flag(s) in ${runs} run(s): ${tally}"
    [[ ${#findings[@]} -gt 0 ]] && printf '%s\n' "${findings[@]}"
    return 0
}

# --------------------------------------------------------------------------
# Entry point
# --------------------------------------------------------------------------

main() {
    trap release_image EXIT

    # Without these preflights a missing yq makes every query come back empty and
    # read as "no annotations", and a stopped daemon lets the tag checks pass
    # (manifest inspect needs no daemon) while every replay silently skips.
    "$YQ" --version >/dev/null 2>&1 ||
        die "yq is not usable (tried '${YQ}'); run 'make yq' or set YQ"
    "$ENGINE" info >/dev/null 2>&1 ||
        die "container engine '${ENGINE}' cannot run containers - is the daemon started? Set ENGINE=podman to use podman instead"

    local base head bumps
    base=$(image_locations "$BASE_REF")
    head=$(image_locations "$HEAD_REF")

    # A bump is a version present for a (file, repo) at head and not at base.
    # Within each group the versions on both sides cancel out first, then what is
    # left is paired. Counting occurrences instead misfires the moment one is
    # inserted or deleted: with [A, B], dropping A promotes an untouched B and
    # invents an "A -> B" bump.
    bumps=$(awk -F'\t' '
        NR == FNR { base[$1 FS $2] = base[$1 FS $2] $3 "\n"; next }
        { head[$1 FS $2] = head[$1 FS $2] $3 "\n" }
        END {
            for (k in head) {
                nh = split(head[k], ht, "\n")
                nb = split(base[k], bt, "\n")
                split("", at); split("", rm); split("", bs); split("", hs)
                for (i = 1; i <= nb; i++) if (bt[i] != "") bs[bt[i]] = 1
                for (i = 1; i <= nh; i++) if (ht[i] != "") hs[ht[i]] = 1
                na = 0; nr = 0
                for (i = 1; i <= nh; i++) if (ht[i] != "" && !(ht[i] in bs)) at[++na] = ht[i]
                for (i = 1; i <= nb; i++) if (bt[i] != "" && !(bt[i] in hs)) rm[++nr] = bt[i]
                split(k, key, FS)
                for (i = 1; i <= na; i++)
                    print key[2] FS at[i] FS (i <= nr ? rm[i] : "") FS key[1]
            }
        }
    ' <(echo "$base") <(echo "$head") | sort -u)

    # Collapse per-file rows into one per (repo, new, old), carrying the files so
    # the annotation check can be scoped to them. The old version goes last: it
    # is empty for a newly referenced image, and IFS collapses consecutive tabs,
    # so an empty middle field would shift the ones after it.
    bumps=$(awk -F'\t' '
        { k = $1 FS $2 FS $3; f[k] = (k in f ? f[k] " " $4 : $4) }
        END { for (k in f) { split(k, p, FS); print p[1] FS p[2] FS f[k] FS p[3] } }
    ' <<<"$bumps" | sort)

    if [[ -z $bumps ]]; then
        echo "No image tag changes between ${BASE_REF} and ${HEAD_REF}."
        return 0
    fi

    CHANGED_FILES=$(git diff --name-only "$BASE_REF" "$HEAD_REF" -- "${SCAN_PATHS[@]}" || true)

    echo "## Image CLI flag drift"
    echo
    echo "Comparing \`${BASE_REF}\` to \`${HEAD_REF}\`."
    echo

    local repo old_tag new_tag files
    while IFS=$'\t' read -r repo new_tag files old_tag; do
        [[ -z $repo ]] && continue
        check_image "$repo" "$old_tag" "$new_tag" "$files"
    done <<<"$bumps"

    if [[ $blocking -gt 0 ]]; then
        echo "**FAIL** - ${blocking} blocking, ${advisory} advisory."
    elif [[ $advisory -gt 0 ]]; then
        echo "**PASS with findings** - ${advisory} advisory finding(s), none blocking."
    else
        echo "**PASS** - no drift."
    fi
    echo
    if [[ $advisory -gt 0 ]]; then
        echo "Advisory findings do not fail this check: flags are read from the manifests"
        echo "rather than from what the controller finally renders, so a flag stripped by a"
        echo "version-gated migration can show up here. A REJECTED flag still means the"
        echo "container will not start with the arguments we render - migrate or drop it in"
        echo "the same PR as the bump."
    fi
    [[ $blocking -gt 0 ]] && return 1
    return 0
}

# The tests source this file for its functions.
if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
    exec 3>&1
    main | tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"
    exit "${PIPESTATUS[0]}"
fi
