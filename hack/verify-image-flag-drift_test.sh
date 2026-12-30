#!/usr/bin/env bash
# Table tests for how verify-image-flag-drift.sh reads the output of docker,
# podman and the parsers it replays. The samples are real output: docker 29,
# podman 6 and vllm/vllm-openai-cpu:v0.31.0. The container engine is a fake, so
# nothing is pulled and no daemon is needed.
#
# Usage: hack/verify-image-flag-drift_test.sh
set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# contexts_for reads manifests through yq, and the tests leave the checkout.
if ! YQ=$(command -v "${YQ:-yq}"); then
    echo "yq not found; run 'make yq' and set YQ=./bin/yq" >&2
    exit 1
fi
YQ=$(cd "$(dirname "$YQ")" && pwd)/$(basename "$YQ")
# shellcheck source=hack/verify-image-flag-drift.sh
source "$here/verify-image-flag-drift.sh"
set +e

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# Outside a git checkout, so flag_sites lists no manifest lines.
cd "$work" || exit 1
# Annotations and the job log go to fd 3, and would annotate this run in CI.
exec 3>/dev/null
unset GITHUB_ACTIONS
sleep() { :; }

# Registry lookups answer from FAKE_MANIFEST, and FAKE_DEBUG for "-D". "run"
# prints the next response queued for the image in its argv, the last one again
# when the queue runs out, and logs the argv to $FAKE/calls. Images marked
# absent fail "image inspect", unpullable ones fail "pull".
export FAKE=$work/fake
ENGINE=$work/engine
cat >"$ENGINE" <<'EOF'
#!/usr/bin/env bash
key() { printf '%s' "${1//[\/:@]/_}"; }
# argparse knowing the flags in FAKE_ARGPARSE, each taking a value. A python
# entrypoint given an option where its script goes fails like python does.
argparse() {
    local entrypoint="" unknown="" a
    shift # run
    while [[ $1 == -* ]]; do
        [[ $1 == --entrypoint ]] && entrypoint=$2
        [[ $1 =~ ^(--entrypoint|--name|-e|-v)$ ]] && shift
        shift
    done
    shift # the image
    if [[ $entrypoint == python* && ${1:-} == -* ]]; then
        echo "unknown option $1"
        echo "usage: ${entrypoint} [option] ... [-c cmd | -m mod | file | -] [arg] ..."
        return 2
    fi
    for a; do
        [[ $a == --help* ]] || continue
        echo "usage: app [options]"
        printf '  %s VALUE\n' $FAKE_ARGPARSE
        return 0
    done
    while (($#)); do
        a=$1
        shift
        [[ $a == --?* ]] || continue
        if [[ " $FAKE_ARGPARSE " != *" ${a%%=*} "* ]]; then
            unknown+=" $a"
        elif [[ $a != *=* ]]; then
            [[ $# -gt 0 && $1 != -* ]] || {
                echo "app: error: argument $a: expected one argument"
                return 2
            }
            shift
        fi
    done
    echo "app: error: unrecognized arguments:$unknown"
    return 2
}
case $1 in
-D)
    printf '%s\n' "${FAKE_DEBUG:-}"
    exit 1
    ;;
manifest)
    [[ ${FAKE_MANIFEST:-} == present ]] && exit 0
    printf '%s\n' "${FAKE_MANIFEST:-}"
    exit 1
    ;;
image) [[ ! -e $FAKE/absent/$(key "${@: -1}") ]] ;;
pull)
    [[ -e $FAKE/unpullable/$(key "${@: -1}") ]] || exit 0
    echo "Error response from daemon: unauthorized: authentication required"
    exit 1
    ;;
run)
    if [[ -n ${FAKE_RUST:-} && $* == *" --entrypoint python3 "* ]]; then
        while [[ $1 != --entrypoint ]]; do shift; done
        echo "$3" >>"$FAKE/probed"
        shift 3 # --entrypoint python3 image
        [[ $FAKE_RUST == stopped ]] && exit 125
        PYTHONPATH=$FAKE exec python3 "$@"
    fi
    printf '%s\037' "$@" >>"$FAKE/runs"
    echo >>"$FAKE/runs"
    if [[ -n ${FAKE_ARGPARSE:-} ]]; then
        argparse "$@"
        exit
    fi
    for arg; do
        dir=$FAKE/run/$(key "$arg")
        [[ -d $dir ]] || continue
        n=$(($(cat "$dir/.n" 2>/dev/null || echo 0) + 1))
        echo "$n" >"$dir/.n"
        while ((n > 1)) && [[ ! -e $dir/$n ]]; do n=$((n - 1)); done
        echo "$*" >>"$FAKE/calls"
        cat "$dir/$n"
        exit 0
    done
    echo "fake engine: nothing queued for: $*"
    exit 125
    ;;
info | rm | rmi | ps | volume) exit 0 ;;
*)
    echo "fake engine: unexpected call: $*" >&2
    exit 2
    ;;
esac
EOF
chmod +x "$ENGINE"

fake_reset() {
    rm -rf "$FAKE"
    mkdir -p "$FAKE/run" "$FAKE/absent" "$FAKE/unpullable"
    : >"$FAKE/runs"
}

# Queue the output of the next run of image $1.
respond() {
    local dir=$FAKE/run/${1//[\/:@]/_} i=1
    mkdir -p "$dir"
    while [[ -e $dir/$i ]]; do i=$((i + 1)); done
    printf '%s\n' "$2" >"$dir/$i"
}

fails=0 total=0
check() { # name want got
    total=$((total + 1))
    [[ $2 == "$3" ]] && return 0
    fails=$((fails + 1))
    printf 'FAIL %s\n  want: %s\n  got:  %s\n' "$1" "$2" "$3"
}

# Every line of want, as a whole line of got.
check_lines() { # name want got
    local line missing=""
    while IFS= read -r line; do
        [[ -z $line ]] || grep -qxF -- "$line" <<<"$3" || missing+="    ${line}"$'\n'
    done <<<"$2"
    total=$((total + 1))
    [[ -z $missing ]] && return 0
    fails=$((fails + 1))
    printf 'FAIL %s\n  missing:\n%s  got:\n%s\n' "$1" "$missing" "    ${3//$'\n'/$'\n'    }"
}

# --- tag_status ---------------------------------------------------------------
# docker says "no such manifest" for a 404 and a quay 401 alike; only -D tells.

# name | manifest inspect | docker -D | want
while IFS='|' read -r name manifest debug want; do
    fake_reset
    got=$(FAKE_MANIFEST=$manifest FAKE_DEBUG=$debug tag_status example.com/app:v1)
    check "tag_status: $name" "$want" "$got"
done <<'EOF'
tag exists|present||present
docker, missing tag|no such manifest: docker.io/library/busybox:nope-xyz|time="2026-12-09T14:53:38+01:00" level=debug msg="continuing on error (errcode.Errors) manifest unknown: manifest unknown"|missing
docker, quay 401 for a missing repository|no such manifest: quay.io/kserve-nonexistent-xyz/app:v1|time="2026-12-09T14:53:45+01:00" level=debug msg="continuing on error (errcode.Errors) unauthorized: access to the requested resource is not authorized"|unknown
docker, ghcr denied|Get "https://ghcr.io/v2/kserve/nope-xyz/manifests/v1": denied||unknown
podman, missing tag|Error: reading image "docker://busybox:nope-xyz": reading manifest nope-xyz in docker.io/library/busybox: manifest unknown||missing
podman, quay 401 for a missing repository|Error: reading image "docker://quay.io/kserve-nonexistent-xyz/app:v1": reading manifest v1 in quay.io/kserve-nonexistent-xyz/app: unauthorized: access to the requested resource is not authorized||unknown
EOF

# --- missing_entrypoint ---------------------------------------------------------
# Only the command itself counts as missing, not a module it imports.

# name | argv prefix | output | want
while IFS='|' read -r name prefix out want; do
    got=present
    missing_entrypoint "$prefix" "$out" >/dev/null && got=missing
    check "missing_entrypoint: $name" "$want" "$got"
done <<'EOF'
module gone|python3 -m vllm.entrypoints.api_server|/opt/venv/bin/python3: No module named vllm.entrypoints.api_server|missing
package without __main__|python3 -m email|/usr/local/bin/python3: No module named email.__main__; 'email' is a package and cannot be directly executed|missing
module present, dependency gone|python3 -m vllm.entrypoints.openai.api_server|ModuleNotFoundError: No module named 'torch'|present
docker, executable gone|nosuchbin|docker: Error response from daemon: failed to create task for container: failed to create shim task: OCI runtime create failed: runc create failed: unable to start container process: error during container init: exec: "nosuchbin": executable file not found in $PATH|missing
docker, path gone|/usr/local/bin/python3.12 -m http.server|docker: Error response from daemon: failed to create task for container: failed to create shim task: OCI runtime create failed: runc create failed: unable to start container process: error during container init: exec: "/usr/local/bin/python3.12": stat /usr/local/bin/python3.12: no such file or directory|missing
podman, executable gone|nosuchbin|Error: runc: runc create failed: unable to start container process: error during container init: exec: "nosuchbin": executable file not found in $PATH: OCI runtime attempted to invoke a command that was not found|missing
podman, path gone|/usr/local/bin/nosuch|Error: runc: runc create failed: unable to start container process: error during container init: exec: "/usr/local/bin/nosuch": stat /usr/local/bin/nosuch: no such file or directory: OCI runtime attempted to invoke a command that was not found|missing
parser ran|vllm serve|usage: vllm serve [model_tag] [options]|present
EOF

# --- names_flag -------------------------------------------------------------------

# name | output | flag | want
while IFS='|' read -r name out flag want; do
    got=no
    names_flag "$out" "$flag" && got=yes
    check "names_flag: $name" "$want" "$got"
done <<'EOF'
pflag|Error: unknown flag: --foo|--foo|yes
Go flag package|flag provided but not defined: -foo|--foo|yes
getopt|unrecognized option '--foo'|--foo|yes
click|Error: No such option: --foo|--foo|yes
argparse, first unknown|vllm: error: unrecognized arguments: --gone-flag --kserve-flag-drift-canary|--gone-flag|yes
longer flag rejected|Error: unknown flag: --max-model-len|--max-model|no
dot is literal|Error: unknown flag: --axb|--a.b|no
EOF

# --- probe: one flag per run, for Go parsers ------------------------------------

# name | output | want
while IFS='|' read -r name out want; do
    fake_reset
    respond example.com/app:v1 "$out"
    check "probe: $name" "$want" "$(probe example.com/app:v1 "" --foo)"
done <<'EOF'
rejected|Error: unknown flag: --foo|rejected
deprecated|Flag --foo has been deprecated, use --bar instead|deprecated|Flag --foo has been deprecated, use --bar instead
container never started|docker: Error response from daemon: failed to create task for container: failed to create shim task: OCI runtime create failed|unknown
help printed|Usage of app:|ok
EOF

# --- listed_flags -------------------------------------------------------------------
# Wrapped description lines can start with a flag; only option lines count.

help_sample=$(
    cat <<'EOF'
usage: vllm serve [model_tag] [options]
  -h, --help            show this help message and exit
  --port PORT           Port number. (default: 8000)
  --max-model-len MAX_MODEL_LEN
  --model MODEL         Name or path of the Hugging Face model to use. It is
  --mm-processor-device {auto,cpu}
  --enable-log-requests, --no-enable-log-requests
                        Enable logging request information, dependent on log
                        level:
                        - INFO: Request ID, parameters and LoRA request.
  --interleave-mm-strings, --no-interleave-mm-strings
                        Enable fully interleaved support for multimodal
                        prompts, while using
                        --chat-template-content-format=string. (default:
                        False)
EOF
)
check "listed_flags: vllm serve --help=all" \
    "--enable-log-requests --help --interleave-mm-strings --max-model-len --mm-processor-device --model --no-enable-log-requests --no-interleave-mm-strings --port" \
    "$(listed_flags "$help_sample" | tr '\n' ' ' | sed 's/ $//')"

# --- replay_prefix: a command the new image lacks ----------------------------
# Blocks unless the old image lacked it too, which a volume may make up for, or
# cannot be pulled. An old image that times out or fails otherwise still blocks:
# a missing command fails at once, so it most likely had it.

# A runtime error that is not a missing command, from docker 29.
broken='docker: Error response from daemon: failed to create task for container: failed to create shim task: OCI runtime create failed: runc create failed: unable to start container process: error during container init: exec: "/etc/passwd": permission denied'

# name | on the stand-in | new image says | old image (has, lacks, silent, broken, unpullable, none) | want
while IFS='|' read -r name stand_in new old want; do
    fake_reset
    contexts=("python3 -m app"$'\t'"--port")
    argvs=()
    image=docker.io/library/app:v2 qimage=docker.io/library/app:v2 qold=docker.io/library/app:v1
    repo=docker.io/library/app label_new=v2 label_old=v1 old_state=pending
    if [[ $stand_in == yes ]]; then
        qrun=docker.io/library/app-cpu:v2 qold=docker.io/library/app-cpu:v1
    else
        qrun=$qimage
    fi
    respond "$qrun" "$new"
    case $old in
    has) respond "$qold" "usage: app [-h] [--port PORT]" ;;
    lacks) respond "$qold" "/usr/local/bin/python3: No module named app" ;;
    silent) respond "$qold" "" ;;
    broken) respond "$qold" "$broken" ;;
    unpullable) touch "$FAKE/absent/${qold//[\/:@]/_}" "$FAKE/unpullable/${qold//[\/:@]/_}" ;;
    none) old_state=none label_old="" ;;
    esac
    out=$(
        blocking=0 advisory=0
        replay_prefix "python3 -m app"
        echo "blocking=${blocking}"
    )
    got=$(grep -m1 -oE '^- (\*\*)?[A-Z]+' <<<"$out" | sed -E 's/^- (\*\*)?//')
    check "missing command: $name" "$want" "${got} $(tail -n 1 <<<"$out")"
done <<'EOF'
old image has it|no|/usr/local/bin/python3: No module named app|has|FAIL blocking=1
old image lacks it too|no|/usr/local/bin/python3: No module named app|lacks|SKIPPED blocking=0
old image times out|no|/usr/local/bin/python3: No module named app|silent|FAIL blocking=1
old image cannot start|no|/usr/local/bin/python3: No module named app|broken|FAIL blocking=1
old image cannot be pulled|no|/usr/local/bin/python3: No module named app|unpullable|UNVERIFIED blocking=0
image not referenced before|no|/usr/local/bin/python3: No module named app|none|UNVERIFIED blocking=0
old stand-in has the module|yes|/opt/venv/bin/python3: No module named app|has|FAIL blocking=1
stand-in lacks the interpreter|yes|docker: Error response from daemon: failed to create task for container: failed to create shim task: OCI runtime create failed: runc create failed: unable to start container process: error during container init: exec: "python3": executable file not found in $PATH|has|UNVERIFIED blocking=0
EOF

# --- replay_whole: argparse --------------------------------------------------------

# Replays one vllm serve container with the given args, queueing the control
# (the help above) and then each run's output. Prints the findings.
replay_vllm() { # args joined by \x1f, outputs of the runs...
    fake_reset
    local argv=$1 tok
    local -a toks=()
    shift
    image=docker.io/vllm/vllm-openai:v0.31.0 qimage=$image qrun=$image qold=""
    repo=docker.io/vllm/vllm-openai label_new=v0.31.0 label_old="" old_state=none
    contexts=() argvs=("vllm serve"$'\t'"$argv")
    IFS=$'\x1f' read -r -a toks <<<"$argv"
    for tok in "${toks[@]}"; do contexts+=("vllm serve"$'\t'"${tok%%=*}"); done
    respond "$qrun" "$help_sample"
    for tok; do respond "$qrun" "$tok"; done
    blocking=0 advisory=0
    replay_prefix "vllm serve"
}

# shellcheck disable=SC2016 # vLLM's own backticks
model_note='With `vllm serve`, you should provide the model as a positional argument or in a config file instead of via the `--model` option. The `--model` option will be removed in a future version.'

out=$(replay_vllm "--model=m"$'\x1f'"--port=8080"$'\x1f'"--gone_flag"$'\x1f'"--max-model=128" "$(
    cat <<EOF
$model_note
usage: vllm [-h] [-v]
            {chat,complete,serve,launch,bench,collect-env,preload,run-batch,snapshot}
            ...
vllm: error: unrecognized arguments: --gone-flag --kserve-flag-drift-canary
EOF
)")
check_lines "argparse: removed, abbreviated and deprecated flags" "$(
    cat <<EOF
- \`vllm serve\`: replayed 4 flag(s) in 1 run(s): 2 ok, 1 rejected, 1 unlisted
- **REJECTED** \`--gone_flag\` - \`vllm serve\` does not know this flag, so the container will not start with the arguments we render
- UNLISTED \`--max-model\` - not in the \`--help\` of \`vllm serve\`: either hidden, or argparse took it as the prefix of a longer flag
- DEPRECATED - $model_note
EOF
)" "$out"

out=$(replay_vllm "--model=m"$'\x1f'"--mm-processor-device=cuda"$'\x1f'"--gone-flag" "$(
    cat <<EOF
$model_note
usage: vllm serve [model_tag] [options]
vllm serve: error: argument --mm-processor-device: invalid choice: 'cuda' (choose from auto, cpu)
EOF
)" "$(
    cat <<EOF
$model_note
vllm: error: unrecognized arguments: --gone-flag --kserve-flag-drift-canary
EOF
)")
check_lines "argparse: a rejected value is retried without its flag" "$(
    cat <<'EOF'
- `vllm serve`: replayed 3 flag(s) in 2 run(s): 2 ok, 1 rejected
- **REJECTED** `--gone-flag` - `vllm serve` does not know this flag, so the container will not start with the arguments we render
- UNVERIFIED `--mm-processor-device` - `vllm serve` rejects its value here, so the other flags ran without it: `vllm serve: error: argument --mm-processor-device: invalid choice: 'cuda' (choose from auto, cpu)`
EOF
)" "$out"
check "argparse: the retry leaves the value out" "--model=m --gone-flag --kserve-flag-drift-canary" \
    "$(tail -n 1 "$FAKE/calls" | grep -oE -- '--model=m.*')"

out=$(replay_vllm "--model=m"$'\x1f'"--port=8080" "RuntimeError: Failed to infer device type")
check_lines "argparse: a run that dies before parsing" "$(
    cat <<'EOF'
- `vllm serve`: replayed 2 flag(s) in 1 run(s): 0 ok, 2 only checked against --help
- UNVERIFIED - a run of `vllm serve` stopped before its unknown-flag check: `RuntimeError: Failed to infer device type`
EOF
)" "$out"

# --- inline shell launches ------------------------------------------------------
# The command an entrypoint script launches, read without running the script.

# Words of each launch, then the flags the script mentions elsewhere after "|".
launches() { # script positional...
    local out
    out=$(shell_launches "$@")
    printf '%s|%s' "$(sed -n 's/^L//p' <<<"$out" | tr '\037' ' ')" "$(sed -n 's/^O//p' <<<"$out")"
}

# name | script | positional parameters | want
while IFS='|' read -r name script params want; do
    # shellcheck disable=SC2086 # params is a word list
    check "shell: $name" "$want" "$(launches "$script" $params | cut -d'|' -f1)"
done <<'EOF'
exec line|cd /app; exec vllm serve /mnt/models --port 8000||vllm serve /mnt/models --port 8000
a variable carrying flags replays every value set|A="--old"; if new; then A="--new /p"; fi; exec vllm serve $A||vllm serve --old --new /p
a plain value takes the first one set|R=0; R=$((W * 2)); exec vllm serve --rank $R||vllm serve --rank 0
an unset variable is 1 as a flag value, else gone|exec vllm serve --address ${DP_ADDRESS} --port 8000 ${EXTRA_ARGS}||vllm serve --address 1 --port 8000
defaults|exec vllm serve ${M:-/mnt/models} --api-server-count ${N:-8}||vllm serve /mnt/models --api-server-count 8
positional parameters|exec vllm serve --port 8000 "$@"|--max-model-len {{.Len}}|vllm serve --port 8000 --max-model-len 1
templates|exec vllm serve --name "{{ .Name }}" --root /{{ .NS }}/{{ .Name }} --p={{ .P }} {{- if .TLS -}}--ssl{{- end }}||vllm serve --name 1 --root /x/x --p=1 --ssl
else branch: a value is dropped, flags are kept|exec vllm serve --port {{ if .P }}{{ .P }}{{ else }}5555{{ end }} {{ if .A }}--a{{ else }}--b{{ end }}||vllm serve --port 1 --a --b
eval with escaped quotes|KV="--kv '{\"a\":1}'"; eval "exec vllm serve ${KV} $@"||vllm serve --kv {"a":1}
an assignment inside an echo is not one|A="--x"; echo "using A=--y"; exec vllm serve ${A}||vllm serve --x
one command without exec|vllm serve /mnt/models --port 8000 $VLLM_ADDITIONAL_ARGS||vllm serve /mnt/models --port 8000
the last command of a one-line list|pip install --upgrade x && cd /app; vllm serve /mnt/models --port 8000||vllm serve /mnt/models --port 8000
a redirection is not a list|vllm serve /mnt/models --port 8000 2>&1||vllm serve /mnt/models --port 8000
a one-line if is not read|if [ -n "$X" ]; then vllm serve --port 8000; fi||
nothing launched|echo start; vllm serve --port 8000; echo done||
EOF

shell_sample=$(
    cat <<'EOF'
# --disable-uvicorn-access-log was the flag before 0.16
VLLM_VERSION=$(vllm --version 2>/dev/null | tail -1)
{{ if .TLS }}TLS_ARGS="--ssl-ciphers {{ .Ciphers }}"
{{ end }}eval "exec vllm serve \
  --port 8000 \
  ${TLS_ARGS} \
  $@"
EOF
)
check "shell: continuation lines, comments and other invocations" \
    "vllm serve --port 8000 --ssl-ciphers 1|--version" "$(launches "$shell_sample")"

# --- contexts_for: a manifest with shell entrypoints, through yq ---------------

tree=$work/tree
git init -q "$tree"
mkdir -p "$tree/config"
cat >"$tree/config/app.yaml" <<'EOF'
containers:
  - image: example.com/app:v2
    command:
      - /bin/bash
      - -c
      - |-
        PORT_ARGS="--port 8000"
        echo "starting $(app --version)"
        eval "exec app serve ${PORT_ARGS} \
          --name {{ .Name }} \
          $@"
      - "--"
    args: ["--max-len", "4096"]
  - image: example.com/app:v2
    command: ["/bin/sh", "-c"]
    args:
      - >
        app serve --folded 1
        --model {{ .Model }}
  - image: example.com/app:v2
    command: ["/bin/sh", "-c"]
    args:
      - |
        for i in 1 2; do app warmup --n "$i"; done
        app serve --never-read
  - image: example.com/app:v2
    command: ["app", "serve"]
    args:
      - --config-text
      - |
        a: 1
      - --plain
EOF
cat >"$tree/config/shell-only.yaml" <<'EOF'
spec:
  containers:
    - image: example.com/app:v2
      command: ["/bin/sh", "-c", "exec app serve --port 8000"]
EOF
git -C "$tree" add -A
HEAD_REF=$(git -C "$tree" write-tree)
got=$(cd "$tree" && contexts_for example.com/app config/app.yaml | tr '\037' ' ')
check_lines "contexts_for: shell entrypoints" "$(
    cat <<'EOF'
app serve	--port
app serve	--name
app serve	--max-len
!ARGV	app serve	--port 8000 --name 1 --max-len 4096
!LAUNCH	app serve	--version
app serve	--folded
app serve	--model
!ARGV	app serve	--folded 1 --model 1
!SHELL		2
app serve	--config-text
app serve	--plain
!ARGV	app serve	--config-text --plain
EOF
)" "$got"

# A launch expands the container env after Kubernetes expands $(NAME) in it,
# from the entries before. A flag's value stays one word, any other splits at
# blanks, and a valueFrom stays unset.
envtree=$work/envtree
git init -q "$envtree"
mkdir -p "$envtree/config"
cat >"$envtree/config/env.yaml" <<'EOF'
containers:
  - image: example.com/app:v2
    command: ["/bin/sh", "-c"]
    args: ['app serve $POD_IP --kv-events-config "$KV" --kv-copy=$KV --port ${PORT} $EXTRA']
    env:
      - name: POD_IP
        valueFrom:
          fieldRef:
            fieldPath: status.podIP
      - name: PORT
        value: "8000"
      - name: KV
        value: |
          {"topic": "kv@$(POD_IP)@{{ .Name }}",
          "port": "$(PORT)", "raw": "$$(PORT)", "later": "$(EXTRA)"}
      - name: EXTRA
        value: --max-len 4096
  - image: example.com/app:v2
    command: ["/bin/sh", "-c"]
    args: ['app serve --kv-events-config "$KV"']
EOF
git -C "$envtree" add -A
got=$(cd "$envtree" && HEAD_REF=$(git write-tree) contexts_for example.com/app config/env.yaml | tr '\037' '|')
kv='{"topic": "kv@x@x", "port": "8000", "raw": "$(PORT)", "later": "$(EXTRA)"}'
check_lines "contexts_for: values from the container env" \
    "!ARGV	app serve	--kv-events-config|${kv}|--kv-copy=${kv}|--port|8000|--max-len|4096"$'\n'"!ARGV	app serve	--kv-events-config|1" "$got"

# --- check_image: a shell launch replayed like a direct one ---------------------

fake_reset
respond example.com/app:v2 "usage: app serve [options]
  --port PORT
  --name NAME
  --folded FOLDED
  --model MODEL
  --config-text CONFIG_TEXT
  --plain"
respond example.com/app:v2 "app: error: unrecognized arguments: --max-len --kserve-flag-drift-canary"
out=$(
    cd "$tree" || exit 1
    blocking=0 advisory=0
    FAKE_MANIFEST=present check_image example.com/app "" v2 config/app.yaml
)
check "check_image: shell launch" "$(
    cat <<'EOF'
### example.com/app

`not referenced before` -> `v2`

- **SKIPPED**: the manifests launch this image through an inline shell script, so the container entrypoint is a shell rather than the binary and its 2 flag(s) were not replayed
- `app serve` runs from an inline shell script: its flags were read from the launch line and the variables the script or its env sets, with a stand-in value where a template or an unset variable decides one
- note: the scripts also mention `--version` outside a launch, so those were not replayed
- `app serve`: replayed 7 flag(s) in 3 run(s): 6 ok, 1 rejected
- **REJECTED** `--max-len` - `app serve` does not know this flag, so the container will not start with the arguments we render
  - `config/app.yaml:13` (not in this diff)
EOF
)" "$out"
check "check_image: the shell launch replays with stand-in values" \
    "serve --port 8000 --name 1 --max-len 4096 --kserve-flag-drift-canary" \
    "$(grep -m1 -oE 'serve --port .*' "$FAKE/calls")"

# The old-image comparison is the one a direct launch gets: a launched command
# the bump removes blocks. Only the script launches it here.
fake_reset
respond example.com/app:v2 "docker: Error response from daemon: failed to create task for container: failed to create shim task: OCI runtime create failed: runc create failed: unable to start container process: error during container init: exec: \"app\": executable file not found in \$PATH"
respond example.com/app:v1 "usage: app serve [options]"
out=$(
    cd "$tree" || exit 1
    blocking=0 advisory=0
    FAKE_MANIFEST=present check_image example.com/app v1 v2 config/shell-only.yaml
    echo "blocking=${blocking}"
)
check "check_image: a shell-launched command the bump removes blocks" "FAIL blocking=1" \
    "$(grep -m1 -oE '^- \*\*FAIL' <<<"$out" | sed 's/^- \*\*//') $(tail -n 1 <<<"$out")"
HEAD_REF=HEAD

# --- main: inline shell launches end to end -------------------------------------
# A bump of a container running the script, replayed on an argparse binary that
# knows the flags below. A launch the static read cannot pin down must give the
# SKIPPED advisory rather than a replay of something else.

# The replay runs the fake logged, as "<entrypoint> <arguments>" without the
# canary, an empty word or one holding a space quoted, joined by "; ". The
# control and the bare --help listings are left out.
replay_runs() {
    local line w out="" run i nflags
    local -a argv
    while IFS= read -r line; do
        IFS=$'\x1f' read -r -a argv <<<"$line"
        run=""
        for ((i = 1; i < ${#argv[@]}; i++)); do
            [[ ${argv[i]} == -* ]] || break
            [[ ${argv[i]} == --entrypoint ]] && run=${argv[i + 1]}
            [[ ${argv[i]} =~ ^(--entrypoint|--name|-e|-v)$ ]] && i=$((i + 1))
        done
        nflags=0
        for w in "${argv[@]:i+1}"; do
            [[ $w == --help=all ]] && continue 2
            [[ $w == "$CANARY" ]] && continue
            [[ $w == --?* && $w != --help ]] && nflags=$((nflags + 1))
            [[ -z $w || $w == *' '* ]] && w="'$w'"
            run+=" $w"
        done
        [[ ${argv[-1]} == --help ]] && ((nflags == 0)) && continue
        out+="; ${run# }"
    done <"$FAKE/runs"
    printf '%s' "${out#; }"
}

e2e=$work/e2e
mkdir -p "$e2e/config"
git init -q "$e2e"
e2e_tree() { # tag script positional...
    local tag=$1 script=$2 p
    shift 2
    printf 'containers:\n  - image: example.com/app:%s\n' "$tag" >"$e2e/config/app.yaml"
    S=$script "$YQ" -i '.containers[0].command = ["/bin/sh", "-c", strenv(S)]' "$e2e/config/app.yaml"
    for p; do P=$p "$YQ" -i '.containers[0].args += [strenv(P)]' "$e2e/config/app.yaml"; done
    git -C "$e2e" add -A
    git -C "$e2e" write-tree
}

# A "\n" in the script or a positional parameter is a newline.
# name | verdict | replay runs | positional parameters | script
while IFS='|' read -r name want_verdict want_runs params script; do
    fake_reset
    read -r -a params <<<"$params"
    params=("${params[@]//\\n/$'\n'}")
    script=${script//\\n/$'\n'}
    base=$(e2e_tree v1 "$script" "${params[@]}")
    head=$(e2e_tree v2 "$script" "${params[@]}")
    out=$(
        set -e # as main runs in the script, unlike the rest of this file
        cd "$e2e"
        blocking=0 advisory=0
        BASE_REF=$base HEAD_REF=$head FAKE_MANIFEST=present \
            FAKE_ARGPARSE="--port --max-model-len --tensor-parallel-size --kv-transfer-config" main
    )
    check "main: $name" "$want_verdict / $want_runs" \
        "$(grep -E '^\*\*(PASS|FAIL)' <<<"$out" | sed -E 's/\*\*//g; s/\.$| finding\(s\), none blocking\.$//') / $(replay_runs)"
done <<'EOF'
a flagless launch is not the script's launch|PASS with findings - 1 advisory|||if [ -n "$DEBUG" ]; then exec sleep infinity; fi\nvllm serve /m --port 8000 --max-model-len 4096 --retired-flag
a flagless launch next to the real one|PASS with findings - 1 advisory|vllm serve /m --port 8000 --retired-flag||if [ -n "$DEBUG" ]; then exec sleep infinity; fi\nexec vllm serve /m --port 8000 --retired-flag
one line of setup and launch|PASS with findings - 1 advisory|vllm serve /m --port 8000 --retired-flag||mkdir -p /cache && vllm serve /m --port 8000 --retired-flag
command from a command substitution|PASS with findings - 1 advisory|||PY=$(command -v python3 || command -v python)\nexec "$PY" -m vllm.entrypoints.openai.api_server --port 8000 --retired-flag
command from an unset variable|PASS with findings - 1 advisory|||exec ${VLLM_BIN} serve --port 8000 --retired-flag
command from a variable the script sets|PASS with findings - 1 advisory|vllm serve /m --port 8000 --retired-flag||BIN=vllm\nexec $BIN serve /m --port 8000 --retired-flag
command from a backquote substitution|PASS with findings - 1 advisory|||exec `command -v vllm` serve /m --port 8000 --retired-flag
command built on an unset variable|PASS with findings - 1 advisory|||exec ${VENV}/bin/vllm serve /m --port 8000 --retired-flag
command from a template|PASS with findings - 1 advisory|||exec {{ .Bin }} serve /m --port 8000 --retired-flag
command from the positional parameters|PASS with findings - 1 advisory|vllm serve /m --port 8000 --retired-flag|x0 vllm serve /m --port 8000 --retired-flag|exec "$@"
positional parameters starting with a flag|PASS with findings - 1 advisory||x0 --port 8000 --retired-flag|exec "$@"
empty command|PASS with findings - 1 advisory|||exec "" --port 8000 --retired-flag
both execs of a one-line if/else|PASS with findings - 1 advisory|vllm serve /m --port 8000; vllm serve /m --retired-flag||if [ -f /etc/flag ]; then exec vllm serve /m --retired-flag; else exec vllm serve /m --port 8000; fi
an empty value next to one with a flag|PASS with findings - 1 advisory|vllm serve /m '' --retired-flag --port 8000||A="''"\nif [ -n "$X" ]; then A="--retired-flag"; fi\nexec vllm serve /m $A --port 8000
interpreter running a script|PASS with findings - 1 advisory|python3 /app/server.py --port 8000 --retired-flag||exec python3 /app/server.py --port 8000 --retired-flag
interpreter with an option before its script|PASS with findings - 1 advisory|||exec python3 -u /app/server.py --port 8000 --retired-flag
a number before a semicolon is a value|PASS - no drift|vllm serve /m --tensor-parallel-size 2||exec vllm serve /m --tensor-parallel-size 2; echo never
a number before a redirection is its descriptor|PASS - no drift|vllm serve /m --port 8000||exec vllm serve /m --port 8000 2>&1
trailing comment|PASS - no drift|vllm serve /m --kv-transfer-config k#v --port 8000||exec vllm serve /m --kv-transfer-config k#v --port 8000 # was --old-flag
multi-line positional parameter|PASS - no drift|vllm serve /m --kv-transfer-config '{ "kv_connector":"X" }'|x0 --kv-transfer-config {\n"kv_connector":"X"\n}|exec vllm serve /m "$@"
EOF

# --- Rust frontend: run the real probe against a stand-in vllm package --------

rust_tree() {
    local repo=$1 tag=$2
    printf 'containers:\n  - image: %s:%s\n' "$repo" "$tag" >"$e2e/config/app.yaml"
    : >"$e2e/config/tokenizer.yaml"
    if [[ $mode == mixed || $mode == tokenizer ]]; then
        printf 'containers:\n  - image: %s:%s\n    command: ["bash", "-c", "exec vllm launch render /m --port 8000"]\n' \
            "$repo" "$tag" >"$e2e/config/tokenizer.yaml"
        [[ $mode == tokenizer ]] && : >"$e2e/config/app.yaml"
    fi
    git -C "$e2e" add -A
    git -C "$e2e" write-tree
}

# Only the overlay changes. The flags live in an unchanged preset.
mkdir -p "$e2e/config/llmisvcconfig"
cat >"$e2e/config/llmisvcconfig/preset.yaml" <<'EOF'
containers:
  - image: vllm/vllm-openai:v0.34.0
    command:
      - bash
      - -c
      - |
        exec vllm serve /mnt/models --root-path /ns/name --enable-ssl-refresh --future-option=42 --port 8000 \
          --disable-uvicorn-access-log --disable-access-log-for-endpoints /health
EOF

rust_bump() {
    local repo=$1 version=$2 mode=$3
    fake_reset
    mkdir -p "$FAKE/vllm" "$FAKE/vllm-$version.dist-info"
    : >"$FAKE/vllm/__init__.py"
    printf 'Name: vllm\nVersion: %s\n' "$version" >"$FAKE/vllm-$version.dist-info/METADATA"
    cat >"$FAKE/vllm/vllm-rs" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$FAKE/rust-args"
case "$FAKE_RUST:$3" in
    broken:--port | refused:--port) echo "loader error"; exit 1 ;;
    old:--port)
        echo "error: invalid value 'kserve-probe' for '--max-log-len <MAX_LOG_LEN>': argument is not implemented in Rust frontend yet"
        exit 2 ;;
    added:--collect-detailed-traces) ;;
    legacy:--disable-uvicorn-access-log | current-log:--disable-access-log-for-endpoints | \
    old:--enable-ssl-refresh | refused:--future-option* | *:--otlp-traces-endpoint | *:--collect-detailed-traces)
        echo "error: invalid value 'x' for '${3%%=*} <VALUE>': argument is not implemented in Rust frontend yet"
        exit 2 ;;
esac
if [[ ${!#} == kserve-probe ]]; then
    echo "error: invalid value 'kserve-probe' for '--max-log-len <MAX_LOG_LEN>': invalid digit found in string"
    exit 2
fi
echo "tokenizer error: failed to fetch model '/nonexistent'"
exit 1
EOF
    chmod +x "$FAKE/vllm/vllm-rs"
    [[ $mode == missing ]] && rm "$FAKE/vllm/vllm-rs"
    base=$(rust_tree "$repo" v0.33.0)
    head=$(rust_tree "$repo" nightly)
    (
        set -e
        cd "$e2e"
        blocking=0 advisory=0
        export FAKE_RUST=$mode FAKE_MANIFEST=present FAKE_ARGPARSE=--port
        BASE_REF=$base HEAD_REF=$head main
    )
}

out=$(rust_bump vllm/vllm-openai 0.35.0+cpu old)
check "Rust: old release matches all three refusals" "0" "$?"
check "Rust: old release fully verified" yes "$(grep -q 'PASS\*\* - no drift' <<<"$out" && echo yes)"
check "Rust: same CPU stand-in" "docker.io/vllm/vllm-openai-cpu:nightly" "$(cat "$FAKE/probed")"
for flag in --port --root-path --enable-ssl-refresh --otlp-traces-endpoint --collect-detailed-traces \
    --enable-lora --lora-modules --max-loras --max-cpu-loras --max-lora-rank --load-format --revision --kv-transfer-config; do
    check "Rust: probes $flag once" 1 "$(grep -cE "^serve /nonexistent $flag( |=|$)" "$FAKE/rust-args")"
done
out=$(rust_bump docker.io/vllm/vllm-omni 0.36.0rc1.dev564+cpu current)
check "Rust: nightly already supports refresh" 0 "$?"
check "Rust: nightly fully verified" yes "$(grep -q 'PASS\*\* - no drift' <<<"$out" && echo yes)"
check "Rust: Omni inherits the main launch" 1 "$(grep -c -- ' --omni ' "$FAKE/rust-args")"
out=$(rust_bump vllm/vllm-openai-cpu 0.36.0 refused)
check "Rust: newly refused preset flag blocks" 1 "$?"
check "Rust: names the refused flag" yes "$(grep -q 'refuses .*--future-option' <<<"$out" && echo yes)"
check "Rust: another flag can still be unverified" yes "$(grep -q 'UNVERIFIED.*--port' <<<"$out" && echo yes)"
out=$(rust_bump vllm/vllm-openai-rocm 0.36.0 added)
check "Rust: newly supported tracing flag blocks" 1 "$?"
check "Rust: names the stale omission" yes "$(grep -q 'accepts .*--collect-detailed-traces' <<<"$out" && echo yes)"
out=$(rust_bump vllm/vllm-openai 0.35.0 current)
check "Rust: early certificate support blocks" 1 "$?"
out=$(rust_bump vllm/vllm-openai 0.36.0 old)
check "Rust: lost certificate support blocks" 1 "$?"
out=$(rust_bump vllm/vllm-openai 0.36.0 broken)
check "Rust: unrelated failure is advisory" 0 "$?"
check "Rust: unrelated failure is visible" yes "$(grep -q 'UNVERIFIED.*--port' <<<"$out" && echo yes)"
out=$(rust_bump vllm/vllm-openai 0.36.0 stopped)
check "Rust: stopped engine is advisory" 0 "$?"
check "Rust: stopped engine is visible" yes "$(grep -q 'UNVERIFIED.*did not finish' <<<"$out" && echo yes)"
out=$(rust_bump vllm/vllm-openai 0.19.0 missing)
check "Rust: no binary does not block" 0 "$?"
check "Rust: missing binary is visible" yes "$(grep -q 'SKIPPED.*vllm-rs' <<<"$out" && echo yes)"
out=$(rust_bump vllm/vllm-openai 0.36.0 legacy)
check "Rust: legacy access-log fallback is inactive" 0 "$?"
out=$(rust_bump vllm/vllm-openai 0.36.0 current-log)
check "Rust: active access-log flag blocks" 1 "$?"
out=$(rust_bump docker.io/vllm/vllm-openai-cpu 0.36.0 mixed)
check "Rust: server and tokenizer bump" yes "$(grep -q 'vllm-rs .*probed' <<<"$out" && echo yes)"
out=$(rust_bump docker.io/vllm/vllm-openai-cpu 0.36.0 tokenizer)
check "Rust: tokenizer alone never uses the frontend" no "$([[ -e $FAKE/probed ]] && echo yes || echo no)"

echo "$((total - fails))/${total} passed"
((fails == 0))
