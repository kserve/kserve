#!/bin/bash

# Copyright 2025 The KServe Authors.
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

# Install KServe LLM InferenceService and all related dependencies using helm.
#
# AUTO-GENERATED from: llmisvc-full-install.definition
# DO NOT EDIT MANUALLY
#
# To regenerate:
#   ./scripts/generate-install-script.py llmisvc-full-install.definition
#
# Usage: llmisvc-full-install.sh [--reinstall|--uninstall]

set -o errexit
set -o nounset
set -o pipefail

#================================================
# Helper Functions (from common.sh)
#================================================

# Utility Functions
# ============================================================================

find_repo_root() {
    local current_dir="${1:-$(pwd)}"
    local skip="${2:-false}"

    while [[ "$current_dir" != "/" ]]; do
        if [[ -e "${current_dir}/.git" ]]; then
            echo "$current_dir"
            return 0
        fi
        current_dir="$(dirname "$current_dir")"
    done

    # Git repository not found
    if [[ "$skip" == "true" ]]; then
        log_warning "Could not find git repository root, using current directory: $PWD"
        echo "$PWD"
        return 0
    else
        log_error "Could not find git repository root"
        exit 1
    fi
}

ensure_dir() {
    local dir_path="${1}"

    if [[ -d "${dir_path}" ]]; then
        return 0
    fi

    mkdir -p "${dir_path}"
}

detect_os() {
    local os=""
    case "$(uname -s)" in
        Linux*)  os="linux" ;;
        Darwin*) os="darwin" ;;
        *)       log_error "Unsupported OS detected: $(uname -s)" ; exit 1 ;;
    esac
    echo "$os"
}

detect_arch() {
    local arch=""
    case "$(uname -m)" in
        x86_64)  arch="amd64" ;;
        aarch64|arm64) arch="arm64" ;;
        *)       log_error "Unsupported architecture detected: $(uname -m)" ; exit 1 ;;
    esac
    echo "$arch"
}

cleanup_bin_dir() {
    # Remove BIN_DIR if it was created by this script
    if [[ "${BIN_DIR_CREATED_BY_SCRIPT:-false}" == "true" ]] && [[ -d "${BIN_DIR:-}" ]]; then
        log_info "Cleaning up BIN_DIR: ${BIN_DIR}"
        rm -rf "${BIN_DIR}"
    fi
}

cleanup() {
    # Call all cleanup functions
    cleanup_bin_dir
}

# Set up trap to run cleanup on exit
trap cleanup EXIT

# Color codes (disable if NO_COLOR is set or not a terminal)
if [[ -z "${NO_COLOR:-}" ]] && [[ -t 1 ]]; then
    BLUE='\033[94m'
    GREEN='\033[92m'
    RED='\033[91m'
    YELLOW='\033[93m'
    RESET='\033[0m'
else
    BLUE=''
    GREEN=''
    RED=''
    YELLOW=''
    RESET=''
fi

log_info() {
    echo -e "${BLUE}[INFO]${RESET} $*" >&2
}

log_error() {
    echo -e "${RED}[ERROR]${RESET} $*" >&2
}

log_success() {
    echo -e "${GREEN}[SUCCESS]${RESET} $*" >&2
}

log_warning() {
    echo -e "${YELLOW}[WARNING]${RESET} $*" >&2
}

is_positive() {
  local input_val="${1:-no}"

  case "${input_val}" in
    0|true|True|yes|Yes|y|Y)
      return 0  # Success - truthy
      ;;
    1|false|False|no|No|n|N)
      return 1  # Failure - falsy
      ;;
    *)
      return 2  # Invalid input
      ;;
  esac
}


# ============================================================================
# Infrastructure Installation Helper Functions
# ============================================================================

# Detect the platform (kind/minikube/openshift/kubernetes)
# Returns: kind, minikube, openshift, or kubernetes
detect_platform() {
    # Check for OpenShift
    if kubectl get clusterversion &>/dev/null; then
        echo "openshift"
        return 0
    fi

    # Check for Kind
    local node_hostname
    node_hostname=$(kubectl get nodes -o jsonpath='{.items[0].metadata.labels.kubernetes\.io/hostname}' 2>/dev/null || echo "")
    if [[ "$node_hostname" == *"kind"* ]]; then
        echo "kind"
        return 0
    fi

    # Check for Minikube
    local current_context
    current_context=$(kubectl config current-context 2>/dev/null || echo "")
    if [[ "$current_context" == *"minikube"* ]]; then
        echo "minikube"
        return 0
    fi

    # Default to standard Kubernetes
    echo "kubernetes"
    return 0
}

# Wait for pods to be created (exist)
# Usage: wait_for_pods_created <namespace> <label-selector> [timeout_seconds]
wait_for_pods_created() {
    local namespace="$1"
    local label_selector="$2"
    local timeout="${3:-60}"
    local elapsed=0

    log_info "Waiting for pods with label '$label_selector' in namespace '$namespace' to be created..."

    while true; do
        # Exclude terminating pods by filtering out Terminating status
        local pod_count=$(kubectl get pods -n "$namespace" -l "$label_selector" \
            --no-headers 2>/dev/null | grep -v "Terminating" | wc -l)

        if [ "$pod_count" -gt 0 ]; then
            log_info "Found $pod_count pod(s) with label '$label_selector'"
            return 0
        fi

        if [ $elapsed -ge $timeout ]; then
            log_error "Timeout waiting for pods with label '$label_selector' to be created"
            return 1
        fi

        sleep 2
        elapsed=$((elapsed + 2))
    done
}

# Wait for pods to be ready
# Usage: wait_for_pods_ready <namespace> <label-selector> [timeout]
wait_for_pods_ready() {
    local namespace="$1"
    local label_selector="$2"
    local timeout="${3:-180s}"

    log_info "Waiting for pods with label '$label_selector' in namespace '$namespace' to be ready..."

    # Get list of non-terminating pods and wait for them
    local pods=$(kubectl get pods -n "$namespace" -l "$label_selector" \
        --no-headers 2>/dev/null | grep -v "Terminating" | awk '{print $1}')

    if [ -z "$pods" ]; then
        log_error "No pods found with label '$label_selector' in namespace '$namespace'"
        return 1
    fi

    for pod in $pods; do
        kubectl wait --for=condition=Ready pod/"$pod" -n "$namespace" --timeout="$timeout" || return 1
    done
}

# Wait for pods to be ready (combines both creation and ready checks)
# Usage: wait_for_pods <namespace> <label-selector> [timeout]
wait_for_pods() {
    local namespace="$1"
    local label_selector="$2"
    local timeout="${3:-180s}"

    # Convert timeout to seconds for pod creation check
    local timeout_seconds="${timeout%s}"
    local timeout_created=60

    # If timeout is longer than 60s, use 60s for creation, rest for ready
    # If timeout is shorter, split it
    if [ "$timeout_seconds" -gt 60 ]; then
        timeout_created=60
    else
        timeout_created=$((timeout_seconds / 3))
    fi

    # First, wait for pods to be created
    wait_for_pods_created "$namespace" "$label_selector" "$timeout_created" || return 1

    # Then, wait for pods to be ready
    wait_for_pods_ready "$namespace" "$label_selector" "$timeout" || return 1

    log_success "Pods with label '$label_selector' in namespace '$namespace' are ready!"
}

# Wait for deployment to be available using kubectl wait
# Usage: wait_for_deployment <namespace> <deployment-name> [timeout]
# Note: This uses kubectl wait --for=condition=Available, which checks deployment status directly
wait_for_deployment() {
    local namespace="$1"
    local deployment_name="$2"
    local timeout="${3:-180s}"

    log_info "Waiting for deployment '$deployment_name' in namespace '$namespace' to be available..."
    if kubectl wait --timeout="$timeout" -n "$namespace" deployment/"$deployment_name" --for=condition=Available; then
        log_success "Deployment '$deployment_name' in namespace '$namespace' is available!"
    else
        log_error "Deployment '$deployment_name' in namespace '$namespace' failed to become available within $timeout"
        log_error "--- Deployment status ---"
        kubectl get deployment "$deployment_name" -n "$namespace" -o wide 2>/dev/null || true
        log_error "--- Pod status ---"
        kubectl get pods -n "$namespace" -l "control-plane=$deployment_name" -o wide 2>/dev/null || true
        log_error "--- Pod describe (last 50 lines) ---"
        kubectl describe pods -n "$namespace" -l "control-plane=$deployment_name" 2>/dev/null | tail -50 || true
        log_error "--- Recent events in namespace '$namespace' ---"
        kubectl get events -n "$namespace" --sort-by='.lastTimestamp' 2>/dev/null | tail -20 || true
        return 1
    fi
}

# Wait for CRD to be established
# Usage: wait_for_crd <crd-name> [timeout]
wait_for_crd() {
    local crd_name="$1"
    local timeout="${2:-60s}"

    log_info "Waiting for CRD '$crd_name' to be established..."

    # Add small delay to allow CRD status to be initialized
    sleep 2

    # Retry logic to handle race condition where .status.conditions may not be initialized yet
    local max_retries=10
    local retry=0
    while [ $retry -lt $max_retries ]; do
        if kubectl wait --for=condition=Established --timeout="$timeout" crd/"$crd_name" 2>/dev/null; then
            return 0
        fi
        retry=$((retry + 1))
        if [ $retry -lt $max_retries ]; then
            log_info "Retry $retry/$max_retries: Waiting for CRD status to be initialized..."
            sleep 3
        fi
    done

    # Final attempt with error output
    kubectl wait --for=condition=Established --timeout="$timeout" crd/"$crd_name"
}

# Wait for multiple CRDs to be established
# Usage: wait_for_crds <timeout> <crd1> <crd2> ...
wait_for_crds() {
    local timeout="$1"
    shift

    for crd in "$@"; do
        wait_for_crd "$crd" "$timeout" || return 1
    done

    log_success "All CRDs are established!"
}

# Update multiple fields in KServe inferenceservice-config ConfigMap
# Usage: update_isvc_config "ingress.enableGatewayApi=true" "deploy.defaultDeploymentMode=Standard"
# Example:
#   update_isvc_config "ingress.enableGatewayApi=true"
#   update_isvc_config "ingress.enableGatewayApi=true" "ingress.className=\"envoy\""
update_isvc_config() {
    if [ $# -eq 0 ]; then
        log_error "No update parameters provided"
        return 1
    fi

    log_info "Updating inferenceservice-config..."

    # Prepare updates as JSON array
    local updates_file
    updates_file=$(mktemp)

    for arg in "$@"; do
        local key="${arg%%=*}"
        local raw_value="${arg#*=}"
        local data_key="${key%%.*}"
        local json_path="${key#*.}"
        local value_json="$raw_value"

        # Smart type detection: auto-quote strings, keep numbers/booleans/JSON as-is
        if [[ ! $raw_value =~ ^\" ]] \
           && [[ ! $raw_value =~ ^-?[0-9]+(\.[0-9]+)?$ ]] \
           && [[ ! $raw_value =~ ^(true|false|null)$ ]] \
           && [[ ! $raw_value =~ ^[{\[] ]]; then
            value_json=$(jq -Rn --arg v "$raw_value" '$v')
        fi

        jq -n \
            --arg data_key "$data_key" \
            --arg path "$json_path" \
            --argjson value "$value_json" \
            '{data_key:$data_key, path:$path, value:$value}' >> "$updates_file"

        log_info "  ✓ $data_key.$json_path = $value_json"
    done

    local updates_json
    updates_json=$(jq -s '.' "$updates_file")
    rm -f "$updates_file"

    # Apply all updates with a single jq invocation
    kubectl get configmap inferenceservice-config -n "${KSERVE_NAMESPACE}" -o json |
        jq --argjson updates "$updates_json" '
            # Helper function to safely set nested paths, creating intermediate objects as needed
            def setpath_safe($parts; $value):
                reduce range(0; ($parts|length)-1) as $i (.;
                    $parts[:$i+1] as $prefix
                    | if getpath($prefix) == null then setpath($prefix; {}) else . end
                )
                | setpath($parts; $value);

            # Apply each update
            reduce $updates[] as $item (.;
                if .data[$item.data_key] == null or .data[$item.data_key] == "" then
                    .data[$item.data_key] = (
                        {}
                        | setpath_safe($item.path | split("."); $item.value)
                        | tojson
                    )
                else
                    .data[$item.data_key] |= (
                        fromjson
                        | setpath_safe($item.path | split("."); $item.value)
                        | tojson
                    )
                end
            )
        ' |
        kubectl apply -f -

    log_success "ConfigMap updated successfully"
}

# Create namespace if it does not exist (skip if already exists)
# Usage: create_or_skip_namespace <namespace>
create_or_skip_namespace() {
    local namespace="$1"

    if kubectl get namespace "$namespace" &>/dev/null; then
        log_info "Namespace '$namespace' already exists"
    else
        log_info "Creating namespace '$namespace'..."
        kubectl create namespace "$namespace"
        log_success "Namespace '$namespace' created"
    fi
}

# Check if required CLI tools exist
# Usage: check_cli_exist <tool1> [tool2] [tool3] ...
check_cli_exist() {
    local missing=()
    for cmd in "$@"; do
        if ! command_exists "$cmd"; then
            missing+=("$cmd")
        fi
    done

    if [ ${#missing[@]} -gt 0 ]; then
        log_error "Required CLI tool(s) not found: ${missing[*]}"
        log_error "Please install missing tool(s) first."
        exit 1
    fi
}

command_exists() {
    command -v "$1" &>/dev/null
}

download_file() {
    local url="$1" output="$2"

    if command_exists curl; then
        curl -fsSL --retry 5 --retry-delay 2 -o "${output}" "${url}"
    elif command_exists wget; then
        # BusyBox and older wget versions lack --retry-on-http-error.
        if wget --help 2>&1 | grep -- '--retry-on-http-error' >/dev/null; then
            wget -q --tries=6 --waitretry=2 --retry-on-http-error=408,429,500,502,503,504 -O "${output}" "${url}"
        else
            retry_command 6 2 wget -q -O "${output}" "${url}"
        fi
    else
        log_error "Neither curl nor wget is available"
        return 1
    fi
}

# Retry a command with delay between attempts
# Usage: retry_command <max_attempts> <delay_seconds> <command...>
# Example: retry_command 3 5 kubectl apply -k "${RUNTIMES_DIR}"
# Returns: 0 on success, 1 on failure after all attempts
retry_command() {
    local max_attempts="$1"
    local delay="$2"
    shift 2
    local attempt=1

    while [ $attempt -le $max_attempts ]; do
        if "$@" 2>&1; then
            return 0
        fi

        if [ $attempt -lt $max_attempts ]; then
            log_warning "Command failed, retrying in ${delay} seconds... (attempt $attempt/$max_attempts)"
            sleep "$delay"
        else
            log_error "Command failed after $max_attempts attempts"
            return 1
        fi
        attempt=$((attempt + 1))
    done
}

# Compare semantic versions (returns 0 if v1 >= v2, 1 otherwise)
# Usage: version_gte "v3.17.3" "v3.16.0"
# Example: version_gte "$current_version" "$required_version" && echo "OK"
version_gte() {
    [ "$1" = "$(printf '%s\n' "$1" "$2" | sort -V | tail -1)" ]
}

# ============================================================================
# Shared Resources Configuration (for dual KServe + LLMISVC installation)
# ============================================================================

determine_shared_resources_config() {
    local install_mode="${1}"
    local enable_kserve="${2}"
    local enable_llmisvc="${3}"

    if ! is_positive "${enable_kserve}" && ! is_positive "${enable_llmisvc}"; then
        return
    fi

    log_info "Determining shared resources configuration (KSERVE=${enable_kserve}, LLMISVC=${enable_llmisvc})..."

    if [ "${install_mode}" = "helm" ]; then
        determine_shared_resources_helm "${enable_kserve}" "${enable_llmisvc}"
    elif [ "${install_mode}" = "kustomize" ]; then
        determine_shared_resources_kustomize
    else
        log_error "INSTALL_MODE not set. Must be 'helm' or 'kustomize'"
        exit 1
    fi
}

determine_shared_resources_helm() {
    local enable_kserve="${1}"
    local enable_llmisvc="${2}"

    local kserve_installed=$(helm list -n "${KSERVE_NAMESPACE}" -q 2>/dev/null | grep -c "^kserve-resources$" || true)
    local llmisvc_installed=$(helm list -n "${KSERVE_NAMESPACE}" -q 2>/dev/null | grep -c "^kserve-llmisvc-resources$" || true)

    if [ "${kserve_installed}" = "0" ] && [ "${llmisvc_installed}" = "0" ]; then
        # First installation - check which components are being enabled
        if is_positive "${enable_kserve}" && is_positive "${enable_llmisvc}"; then
            # Both enabled: kserve-resources installs first and creates shared resources
            log_info "[Helm] First install (both) - kserve-resources creates shared resources, llmisvc-resources does not"
            LLMISVC_EXTRA_ARGS="${LLMISVC_EXTRA_ARGS:-} --set kserve.createSharedResources=false"
        elif is_positive "${enable_kserve}" && ! is_positive "${enable_llmisvc}"; then
            # Only kserve enabled: kserve-resources creates shared resources
            log_info "[Helm] First install (kserve only) - kserve-resources will create shared resources"
            # Use default value (true) - no extra args needed
        elif ! is_positive "${enable_kserve}" && is_positive "${enable_llmisvc}"; then
            # Only llmisvc enabled: llmisvc-resources creates shared resources
            log_info "[Helm] First install (llmisvc only) - llmisvc-resources will create shared resources"
            # Use default value (true) - no extra args needed
        else
            # Neither enabled - shouldn't reach here
            log_error "[Helm] No components enabled"
            return 1
        fi
    elif [ "${kserve_installed}" = "1" ] && [ "${llmisvc_installed}" = "0" ]; then
        log_info "[Helm] Only kserve-resources installed - setting createSharedResources=false for LLMISVC"
        LLMISVC_EXTRA_ARGS="${LLMISVC_EXTRA_ARGS:-} --set kserve.createSharedResources=false"
    elif [ "${kserve_installed}" = "0" ] && [ "${llmisvc_installed}" = "1" ]; then
        log_info "[Helm] Only kserve-llmisvc-resources installed - setting createSharedResources=false for KSERVE"
        KSERVE_EXTRA_ARGS="${KSERVE_EXTRA_ARGS:-} --set kserve.createSharedResources=false"
    else
        local kserve_has_false=$(helm get values kserve-resources -n "${KSERVE_NAMESPACE}" 2>/dev/null | grep -c "createSharedResources: false" || true)

        if [ "${kserve_has_false}" = "1" ]; then
            log_info "[Helm] Maintaining createSharedResources=false for KSERVE"
            KSERVE_EXTRA_ARGS="${KSERVE_EXTRA_ARGS:-} --set kserve.createSharedResources=false"
        else
            log_info "[Helm] Setting createSharedResources=false for LLMISVC"
            LLMISVC_EXTRA_ARGS="${LLMISVC_EXTRA_ARGS:-} --set kserve.createSharedResources=false"
        fi
    fi
}

determine_shared_resources_kustomize() {
    KSERVE_INSTALLED=$(kubectl get deployment kserve-controller-manager -n "${KSERVE_NAMESPACE}" 2>/dev/null | grep -c "kserve-controller-manager" || true)
    LLMISVC_INSTALLED=$(kubectl get deployment llmisvc-controller-manager -n "${KSERVE_NAMESPACE}" 2>/dev/null | grep -c "llmisvc-controller-manager" || true)
    
    export KSERVE_INSTALLED
    export LLMISVC_INSTALLED

    log_info "[Kustomize] Installation status(0: not installed, 1: installed): KSERVE=${KSERVE_INSTALLED}, LLMISVC=${LLMISVC_INSTALLED}"
}

# ============================================================================

# Set environment variable based on priority order:
# Priority: 1. Runtime env > 2. Component env > 3. Global env > 4. Component default
# Usage: set_env_with_priority VAR_NAME COMPONENT_ENV_VALUE GLOBAL_ENV_VALUE DEFAULT_VALUE
set_env_with_priority() {
    local var_name="$1"
    local component_value="$2"
    local global_value="$3"
    local default_value="$4"

    # Get current value
    local current_value
    eval "current_value=\${${var_name}}"

    # If current value exists and differs from default, it's a runtime value - keep it
    if [ -n "$current_value" ] && [ -n "$default_value" ] && [ "$current_value" != "$default_value" ]; then
        # This is a runtime value, keep it
        return
    fi

    # Apply priority: component env > global env > default
    if [ -n "$component_value" ]; then
        eval "export $var_name=\"$component_value\""
    elif [ -n "$global_value" ]; then
        eval "export $var_name=\"$global_value\""
    fi
    # If both are empty, variable keeps its default value
}

#================================================
# Determine repository root using find_repo_root
#================================================

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]:-.}")" && pwd)"
REPO_ROOT="$(find_repo_root "${SCRIPT_DIR}" "true")"
export REPO_ROOT

# Set up BIN_DIR - use repo bin if it exists, otherwise use temp directory
if [[ -d "${REPO_ROOT}/bin" ]]; then
    export BIN_DIR="${REPO_ROOT}/bin"
else
    export BIN_DIR="$(mktemp -d)"
    log_info "Using temp BIN_DIR: ${BIN_DIR}"
fi

export PATH="${BIN_DIR}:${PATH}"

REINSTALL="${REINSTALL:-false}"
UNINSTALL="${UNINSTALL:-false}"
FORCE_UPGRADE="${FORCE_UPGRADE:-false}"

if [[ "$*" == *"--uninstall"* ]]; then
    UNINSTALL=true
elif [[ "$*" == *"--reinstall"* ]]; then
    REINSTALL=true
elif [[ "$*" == *"--force-upgrade"* ]]; then
    FORCE_UPGRADE=true
fi

export REINSTALL
export UNINSTALL
export FORCE_UPGRADE

# RELEASE mode (from definition file)
RELEASE="true"
export RELEASE

#================================================
# Version Dependencies (from kserve-deps.env)
#================================================

GOLANGCI_LINT_VERSION=v2.15.0
CONTROLLER_TOOLS_VERSION=v0.21.0
YQ_VERSION=v4.52.1
HELM_VERSION=v3.16.3
KUSTOMIZE_VERSION=v5.8.1
HELM_DOCS_VERSION=v1.12.0
POETRY_VERSION=1.8.3
UV_VERSION=0.7.8
RUFF_VERSION=0.14.13
SHELLCHECK_VERSION=v0.11.0
CODESPELL_VERSION=2.4.3
PINACT_VERSION=v3.9.0
KIND_VERSION=v0.30.0
CLOUD_PROVIDER_KIND_VERSION=v0.12.0
CERT_MANAGER_VERSION=v1.17.0
ENVOY_GATEWAY_VERSION=v1.8.1
ENVOY_AI_GATEWAY_VERSION=v1.3.0
KNATIVE_OPERATOR_VERSION=v1.21.1
KNATIVE_SERVING_VERSION=1.21.1
KEDA_OTEL_ADDON_VERSION=v0.0.6
PROMETHEUS_VERSION=83.4.0
PROMETHEUS_ADAPTER_VERSION=5.3.0
JAEGER_VERSION=4.7.0
KSERVE_VERSION=v0.22.0-rc1
ISTIO_VERSION=1.31.2
KEDA_VERSION=2.21.1
OPENTELEMETRY_OPERATOR_VERSION=0.114.1
LWS_VERSION=v1.0.0
GATEWAY_API_VERSION=v1.6.2
GIE_VERSION=v1.6.2
LLMD_ROUTER_VERSION=v1.1.0

#================================================
# Global Variables (from global-vars.env)
#================================================
# These provide default namespace values that can be overridden
# by environment variables or GLOBAL_ENV settings below

KEDA_NAMESPACE="${KEDA_NAMESPACE:-keda}"
KSERVE_NAMESPACE="${KSERVE_NAMESPACE:-kserve}"
PROMETHEUS_NAMESPACE="${PROMETHEUS_NAMESPACE:-monitoring}"
PROMETHEUS_ADAPTER_NAMESPACE="${PROMETHEUS_ADAPTER_NAMESPACE:-monitoring}"
OTEL_NAMESPACE="${OTEL_NAMESPACE:-opentelemetry-operator}"
OPERATOR_NAMESPACE="${OPERATOR_NAMESPACE:-knative-operator}"
SERVING_NAMESPACE="${SERVING_NAMESPACE:-knative-serving}"
ISTIO_NAMESPACE="${ISTIO_NAMESPACE:-istio-system}"
GATEWAY_NAMESPACE="${GATEWAY_NAMESPACE:-kserve}"
DEPLOYMENT_MODE="${DEPLOYMENT_MODE:-Knative}"
GATEWAY_NETWORK_LAYER="${GATEWAY_NETWORK_LAYER:-false}"
ENABLE_KSERVE="${ENABLE_KSERVE:-true}"
ENABLE_LLMISVC="${ENABLE_LLMISVC:-false}"
ENABLE_LOCALMODEL="${ENABLE_LOCALMODEL:-false}"
EMBED_MANIFESTS="${EMBED_MANIFESTS:-false}"
EMBED_TEMPLATES="${EMBED_TEMPLATES:-false}"
KSERVE_CUSTOM_ISVC_CONFIGS="${KSERVE_CUSTOM_ISVC_CONFIGS:-}"

#================================================
# Component-Specific Variables
#================================================

PLATFORM="${PLATFORM:-$(detect_platform)}"
TEMPLATE_DIR="${REPO_ROOT}/hack/setup/infra/external-lb/templates"
GATEWAYCLASS_NAME="${GATEWAYCLASS_NAME:-envoy}"
CONTROLLER_NAME="${CONTROLLER_NAME:-gateway.envoyproxy.io/gatewayclass-controller}"
GATEWAY_NAME="kserve-ingress-gateway"
INSTALL_MODE="helm"
USE_LOCAL_CHARTS="${USE_LOCAL_CHARTS:-false}"
CHARTS_DIR="${REPO_ROOT}/charts"
SET_KSERVE_VERSION="${SET_KSERVE_VERSION:-}"
SHARED_EXTRA_ARGS="${SHARED_EXTRA_ARGS:-}"
ENABLE_KSERVE="${ENABLE_KSERVE:-true}"
ENABLE_LLMISVC="${ENABLE_LLMISVC:-${LLMISVC:-false}}"
ENABLE_LOCALMODEL="${ENABLE_LOCALMODEL:-${LOCALMODEL:-false}}"
CRD_CHARTS=()
RESOURCE_CHARTS=()
RESOURCE_EXTRA_ARGS_LIST=()
TARGET_DEPLOYMENT_NAMES=()
INSTALL_RUNTIMES="${INSTALL_RUNTIMES:-${ENABLE_KSERVE:-false}}"
INSTALL_LLMISVC_CONFIGS="${INSTALL_LLMISVC_CONFIGS:-${ENABLE_LLMISVC:-false}}"
RUNTIME_CONFIG_CHART_NAME="kserve-runtime-configs"

#================================================
# Template Functions (EMBED_TEMPLATES MODE)
#================================================

# ============================================================================
# Template Functions: external-lb
# ============================================================================

get_metallb_config() {
    cat <<'METALLB_CONFIG_EOF'
apiVersion: v1
kind: ConfigMap
metadata:
  namespace: metallb-system
  name: config
data:
  config: |
    address-pools:
    - name: default
      protocol: layer2
      addresses:
      - {{START}}-{{END}}
METALLB_CONFIG_EOF
}



#================================================
# Component Functions
#================================================

# ----------------------------------------
# CLI/Component: helm
# ----------------------------------------



install_helm() {
    local os=$(detect_os)
    local arch=$(detect_arch)
    local archive_name="helm-${HELM_VERSION}-${os}-${arch}.tar.gz"
    local download_url="https://get.helm.sh/${archive_name}"

    log_info "Installing Helm ${HELM_VERSION} for ${os}/${arch}..."

    # Check if helm is already installed in BIN_DIR with the exact required version
    if [[ -f "${BIN_DIR}/helm" ]]; then
        local current_version=$("${BIN_DIR}/helm" version --template='{{.Version}}' 2>/dev/null)
        if [[ "$current_version" == "$HELM_VERSION" ]]; then
            log_info "Helm ${current_version} is already installed in ${BIN_DIR}"
            return 0
        fi
        [[ -n "$current_version" ]] && log_info "Replacing Helm ${current_version} with ${HELM_VERSION} in ${BIN_DIR}..."
    fi

    local temp_dir temp_file
    temp_dir=$(mktemp -d)
    temp_file="${temp_dir}/${archive_name}"

    if ! download_file "${download_url}" "${temp_file}"; then
        rm -rf "${temp_dir}"
        exit 1
    fi

    tar -xzf "${temp_file}" -C "${temp_dir}"

    local binary_path="${temp_dir}/${os}-${arch}/helm"

    if [[ ! -f "${binary_path}" ]]; then
        log_error "helm binary not found in archive" >&2
        rm -rf "${temp_dir}"
        exit 1
    fi

    chmod +x "${binary_path}"

    if [[ -w "${BIN_DIR}" ]]; then
        mv "${binary_path}" "${BIN_DIR}/helm"
    else
        sudo mv "${binary_path}" "${BIN_DIR}/helm"
    fi

    rm -rf "${temp_dir}"

    log_success "Successfully installed Helm ${HELM_VERSION} to ${BIN_DIR}/helm"
    "${BIN_DIR}/helm" version
}

# ----------------------------------------
# CLI/Component: yq
# ----------------------------------------



install_yq() {
    local os=$(detect_os)
    local arch=$(detect_arch)
    local binary_name="yq_${os}_${arch}"
    local download_url="https://github.com/mikefarah/yq/releases/download/${YQ_VERSION}/${binary_name}"

    log_info "Installing yq ${YQ_VERSION} for ${os}/${arch}..."

    if [[ -x "${BIN_DIR}/yq" ]]; then
        local current_version=$("${BIN_DIR}/yq" --version 2>&1 | awk 'match($0, /v[0-9.]+/) {print substr($0, RSTART, RLENGTH)}')
        # Normalize version format (add 'v' prefix if missing)
        [[ -n "$current_version" && "$current_version" != v* ]] && current_version="v${current_version}"
        if [[ -n "$current_version" ]] && version_gte "$current_version" "$YQ_VERSION"; then
            log_info "yq ${current_version} is already installed in ${BIN_DIR} (>= ${YQ_VERSION})"
            return 0
        fi
        [[ -n "$current_version" ]] && log_info "Upgrading yq from ${current_version} to ${YQ_VERSION}..."
    fi

    local temp_file
    temp_file=$(mktemp)

    if ! download_file "${download_url}" "${temp_file}"; then
        rm -f "${temp_file}"
        exit 1
    fi

    chmod +x "${temp_file}"

    if [[ -w "${BIN_DIR}" ]]; then
        mv "${temp_file}" "${BIN_DIR}/yq"
    else
        sudo mv "${temp_file}" "${BIN_DIR}/yq"
    fi

    log_success "Successfully installed yq ${YQ_VERSION} to ${BIN_DIR}/yq"
    "${BIN_DIR}/yq" --version
}

# ----------------------------------------
# CLI/Component: external-lb
# ----------------------------------------

uninstall_external_lb() {
    log_info "Uninstalling External LoadBalancer for platform: ${PLATFORM}"

    case "${PLATFORM}" in
        kind)
            if pgrep -f cloud-provider-kind > /dev/null; then
                log_info "Stopping cloud-provider-kind..."
                pkill -f cloud-provider-kind || true
                log_success "cloud-provider-kind stopped"
            else
                log_info "cloud-provider-kind is not running"
            fi
            ;;

        minikube)
            log_info "Disabling MetalLB addon..."
            minikube addons disable metallb 2>/dev/null || true
            log_success "MetalLB disabled"
            ;;

        openshift|kubernetes)
            log_info "Platform ${PLATFORM} does not require external LB teardown. Skipping."
            ;;
    esac

    log_success "External LoadBalancer uninstalled for ${PLATFORM}!"
}

install_external_lb() {
    if [ "$REINSTALL" = true ]; then
        log_info "Reinstalling External LoadBalancer..."
        uninstall_external_lb
    fi

    log_info "Setting up External LoadBalancer for platform: ${PLATFORM}"

    case "${PLATFORM}" in
        kind)
            log_info "Installing cloud-provider-kind for KIND cluster..."

            if ! command_exists cloud-provider-kind; then
                log_info "Installing cloud-provider-kind ${CLOUD_PROVIDER_KIND_VERSION}..."
                go install "sigs.k8s.io/cloud-provider-kind@${CLOUD_PROVIDER_KIND_VERSION}"

                if ! command_exists cloud-provider-kind; then
                    log_error "Failed to install cloud-provider-kind. Make sure GOPATH/bin is in your PATH."
                    exit 1
                fi
            fi

            if pgrep -f cloud-provider-kind > /dev/null; then
                log_info "cloud-provider-kind is already running"
            else
                log_info "Starting cloud-provider-kind..."
                nohup cloud-provider-kind > /dev/null 2>&1 &
                sleep 2

                if pgrep -f cloud-provider-kind > /dev/null; then
                    log_success "cloud-provider-kind started successfully"
                else
                    log_error "Failed to start cloud-provider-kind"
                    exit 1
                fi
            fi
            ;;

        minikube)
            log_info "Setting up MetalLB for Minikube cluster..."

            log_info "Enabling MetalLB addon..."
            minikube addons enable metallb
            kubectl wait --for=condition=ready pod -l app=metallb -n metallb-system --timeout=60s

            MINIKUBE_IP=$(minikube ip)
            if [[ -z "${MINIKUBE_IP}" ]]; then
                log_error "Failed to get minikube IP"
                exit 1
            fi

            log_info "Minikube IP: ${MINIKUBE_IP}"

            PREFIX=${MINIKUBE_IP%.*}
            START=${METALLB_IP_RANGE_START:-${PREFIX}.200}
            END=${METALLB_IP_RANGE_END:-${PREFIX}.235}

            log_info "Configuring MetalLB IP range: ${START}-${END}"

            if [ "$EMBED_TEMPLATES" = "true" ]; then
                get_metallb_config | \
                    sed -e "s/{{START}}/${START}/g" -e "s/{{END}}/${END}/g" | \
                    kubectl apply -f -
            else
                sed -e "s/{{START}}/${START}/g" -e "s/{{END}}/${END}/g" \
                    "${TEMPLATE_DIR}/metallb-config.yaml.tmpl" | kubectl apply -f -
            fi

            kubectl rollout restart deployment controller -n metallb-system
            kubectl rollout status deployment controller -n metallb-system --timeout=60s

            log_success "MetalLB configured successfully with IP range: ${START}-${END}"
            ;;

        openshift|kubernetes)
            log_info "Platform ${PLATFORM} does not require external LB setup. Skipping."
            return 0
            ;;

        *)
            log_error "Unknown platform: ${PLATFORM}"
            exit 1
            ;;
    esac

    log_success "External LoadBalancer setup completed for ${PLATFORM}!"
}

# ----------------------------------------
# CLI/Component: cert-manager
# ----------------------------------------

uninstall_cert_manager() {
    log_info "Uninstalling cert-manager..."
    helm uninstall cert-manager -n cert-manager 2>/dev/null || true
    kubectl delete all --all -n cert-manager --force --grace-period=0 2>/dev/null || true
    kubectl delete namespace cert-manager --wait=true --timeout=60s --force --grace-period=0 2>/dev/null || true
    log_success "cert-manager uninstalled"
}

install_cert_manager() {
    if helm list -n cert-manager 2>/dev/null | grep -q "cert-manager"; then
        if [ "$REINSTALL" = false ]; then
            log_info "cert-manager is already installed. Use --reinstall to reinstall."
            return 0
        else
            log_info "Reinstalling cert-manager..."
            uninstall_cert_manager
        fi
    fi

    log_info "Adding cert-manager Helm repository..."
    helm repo add jetstack https://charts.jetstack.io --force-update

    log_info "Installing cert-manager ${CERT_MANAGER_VERSION}..."
    helm install \
        cert-manager jetstack/cert-manager \
        --namespace cert-manager \
        --create-namespace \
        --version "${CERT_MANAGER_VERSION}" \
        --set crds.enabled=true \
        --wait

    log_success "Successfully installed cert-manager ${CERT_MANAGER_VERSION} via Helm"

    wait_for_pods "cert-manager" "app in (cert-manager,webhook,cainjector)" "180s"

    log_success "cert-manager is ready!"
}

# ----------------------------------------
# CLI/Component: gateway-api-crd
# ----------------------------------------

uninstall_gateway_api_crd() {
    log_info "Uninstalling Gateway API CRDs..."
    kubectl delete -f "https://github.com/kubernetes-sigs/gateway-api/releases/download/${GATEWAY_API_VERSION}/standard-install.yaml" --ignore-not-found=true 2>/dev/null || true
    log_success "Gateway API CRDs uninstalled"
}

install_gateway_api_crd() {
    if kubectl get crd gateways.gateway.networking.k8s.io &>/dev/null; then
        if [ "$REINSTALL" = false ]; then
            log_info "Gateway API CRDs are already installed. Use --reinstall to reinstall."
            return 0
        else
            log_info "Reinstalling Gateway API CRDs..."
            uninstall_gateway_api_crd
        fi
    fi

    log_info "Installing Gateway API CRDs ${GATEWAY_API_VERSION}..."
    kubectl apply -f "https://github.com/kubernetes-sigs/gateway-api/releases/download/${GATEWAY_API_VERSION}/standard-install.yaml"

    log_success "Successfully installed Gateway API CRDs ${GATEWAY_API_VERSION}"

    wait_for_crds "60s" \
        "gateways.gateway.networking.k8s.io" \
        "gatewayclasses.gateway.networking.k8s.io"

    log_success "Gateway API CRDs are ready!"
}

# ----------------------------------------
# CLI/Component: gateway-api-extension-crd
# ----------------------------------------

uninstall_gateway_api_extension_crd() {
    log_info "Uninstalling Gateway Inference Extension CRD..."
    kubectl delete -f "https://github.com/kubernetes-sigs/gateway-api-inference-extension/releases/download/${GIE_VERSION}/v1-manifests.yaml" --ignore-not-found=true 2>/dev/null || true
    log_info "Uninstalling llm-d CRDs from llm-d-router ${LLMD_ROUTER_VERSION}..."
    kubectl delete -f "https://github.com/llm-d/llm-d-router/releases/download/${LLMD_ROUTER_VERSION}/manifests.yaml" --ignore-not-found=true 2>/dev/null || true
    log_success "Gateway Inference Extension CRDs uninstalled"
}

install_gateway_api_extension_crd() {
    if kubectl get crd inferencepools.inference.networking.k8s.io &>/dev/null; then
        if [ "$REINSTALL" = false ]; then
            log_info "Gateway Inference Extension CRDs are already installed. Use --reinstall to reinstall."
            return 0
        else
            log_info "Reinstalling Gateway Inference Extension CRDs..."
            uninstall_gateway_api_extension_crd
        fi
    fi

    log_info "Installing Gateway Inference Extension CRD ${GIE_VERSION}..."
    kubectl apply -f "https://github.com/kubernetes-sigs/gateway-api-inference-extension/releases/download/${GIE_VERSION}/v1-manifests.yaml"

    log_success "Successfully installed Gateway Inference Extension CRDs ${GIE_VERSION}"

    log_info "Installing llm-d.ai CRDs from llm-d-router ${LLMD_ROUTER_VERSION}..."
    kubectl apply -f "https://github.com/llm-d/llm-d-router/releases/download/${LLMD_ROUTER_VERSION}/manifests.yaml"

    wait_for_crds "60s" \
        "inferencepools.inference.networking.k8s.io" \
        "inferenceobjectives.llm-d.ai" \
        "inferencemodelrewrites.llm-d.ai"

    log_success "Gateway Inference Extension CRDs are ready!"
}

# ----------------------------------------
# CLI/Component: envoy-gateway
# ----------------------------------------

uninstall_envoy_gateway() {
    log_info "Uninstalling Envoy Gateway..."
    kubectl delete gatewayclass envoy --ignore-not-found=true --force --grace-period=0 2>/dev/null || true
    helm uninstall eg -n envoy-gateway-system 2>/dev/null || true
    kubectl delete all --all -n envoy-gateway-system --force --grace-period=0 2>/dev/null || true
    kubectl delete namespace envoy-gateway-system --wait=true --timeout=60s --force --grace-period=0 2>/dev/null || true
    log_success "Envoy Gateway uninstalled"
}

install_envoy_gateway() {
    if helm list -n envoy-gateway-system 2>/dev/null | grep -q "eg"; then
        if [ "$REINSTALL" = false ]; then
            log_info "Envoy Gateway is already installed. Use --reinstall to reinstall."
            return 0
        else
            log_info "Reinstalling Envoy Gateway..."
            uninstall_envoy_gateway
        fi
    fi

    log_info "Installing Envoy Gateway CRDs ${ENVOY_GATEWAY_VERSION}..."
    helm show crds oci://docker.io/envoyproxy/gateway-helm \
        --version "${ENVOY_GATEWAY_VERSION}" \
        | yq 'select(.spec.group == "gateway.envoyproxy.io")' \
        | kubectl apply --server-side --force-conflicts -f -

    wait_for_crds "60s" \
        "backends.gateway.envoyproxy.io" \
        "backendtrafficpolicies.gateway.envoyproxy.io" \
        "clienttrafficpolicies.gateway.envoyproxy.io" \
        "envoyextensionpolicies.gateway.envoyproxy.io" \
        "envoypatchpolicies.gateway.envoyproxy.io" \
        "envoyproxies.gateway.envoyproxy.io" \
        "httproutefilters.gateway.envoyproxy.io" \
        "securitypolicies.gateway.envoyproxy.io"

    log_info "Installing Envoy Gateway ${ENVOY_GATEWAY_VERSION}..."
    helm upgrade -i eg oci://docker.io/envoyproxy/gateway-helm \
        --version "${ENVOY_GATEWAY_VERSION}" \
        -n envoy-gateway-system \
        --create-namespace \
        --skip-crds \
        --wait

    log_success "Successfully installed Envoy Gateway ${ENVOY_GATEWAY_VERSION} via Helm"

    wait_for_pods "envoy-gateway-system" "control-plane=envoy-gateway" "300s"

    log_success "Envoy Gateway is ready!"
}

# ----------------------------------------
# CLI/Component: envoy-ai-gateway
# ----------------------------------------

uninstall_envoy_ai_gateway() {
    log_info "Uninstalling Envoy AI Gateway..."
    helm uninstall aieg -n envoy-ai-gateway-system 2>/dev/null || true
    helm uninstall aieg-crd -n envoy-ai-gateway-system 2>/dev/null || true
    kubectl delete all --all -n envoy-ai-gateway-system --force --grace-period=0 2>/dev/null || true
    kubectl delete namespace envoy-ai-gateway-system --wait=true --timeout=60s --force --grace-period=0 2>/dev/null || true
    kubectl delete all --all -n redis-system --force --grace-period=0 2>/dev/null || true
    kubectl delete namespace redis-system --wait=true --timeout=60s --force --grace-period=0 2>/dev/null || true
    log_success "Envoy AI Gateway uninstalled"
}

install_envoy_ai_gateway() {
    local reinstall=false
    if helm list -n envoy-ai-gateway-system 2>/dev/null | grep -q "aieg"; then
        if [ "$REINSTALL" = false ]; then
            log_info "Envoy AI Gateway is already installed. Use --reinstall to reinstall."
            return 0
        fi
        reinstall=true
    fi

    check_cli_exist curl
    (
        local values_dir file
        local base_url="https://raw.githubusercontent.com/envoyproxy/ai-gateway/${ENVOY_AI_GATEWAY_VERSION}"
        values_dir=$(mktemp -d)
        trap 'rm -rf "${values_dir}"' EXIT

        for file in manifests/envoy-gateway-values.yaml examples/inference-pool/envoy-gateway-values-addon.yaml; do
            log_info "Downloading ${base_url}/${file}"
            download_file "${base_url}/${file}" "${values_dir}/${file##*/}"
        done

        if [ "$reinstall" = true ]; then
            log_info "Reinstalling Envoy AI Gateway..."
            uninstall_envoy_ai_gateway
        fi

        log_info "Updating Envoy Gateway ${ENVOY_GATEWAY_VERSION} to add inference pool support for Envoy AI Gateway..."
        # Keep Envoy proxies in envoy-gateway-system when the inference pool add-on defaults to GatewayNamespace.
        helm upgrade -i eg oci://docker.io/envoyproxy/gateway-helm \
            --version "${ENVOY_GATEWAY_VERSION}" \
            -n envoy-gateway-system \
            --create-namespace \
            --skip-crds \
            -f "${values_dir}/envoy-gateway-values.yaml" \
            -f "${values_dir}/envoy-gateway-values-addon.yaml" \
            --set config.envoyGateway.provider.kubernetes.deploy.type=ControllerNamespace \
            --wait
    )

    log_success "Successfully Updated Envoy Gateway ${ENVOY_GATEWAY_VERSION} for Envoy AI Gateway"

    log_info "Installing Envoy AI Gateway CRDs ${ENVOY_AI_GATEWAY_VERSION}..."
    helm upgrade -i aieg-crd oci://docker.io/envoyproxy/ai-gateway-crds-helm \
        --version "${ENVOY_AI_GATEWAY_VERSION}" \
        --namespace envoy-ai-gateway-system \
        --create-namespace

    log_info "Installing Envoy AI Gateway ${ENVOY_AI_GATEWAY_VERSION}..."
    helm upgrade -i aieg oci://docker.io/envoyproxy/ai-gateway-helm \
        --version "${ENVOY_AI_GATEWAY_VERSION}" \
        --namespace envoy-ai-gateway-system \
        --create-namespace

    kubectl wait --timeout=2m -n envoy-ai-gateway-system deployment/ai-gateway-controller --for=condition=Available
    log_success "Envoy AI Gateway ${ENVOY_AI_GATEWAY_VERSION} is ready!"
}

# ----------------------------------------
# CLI/Component: gateway-api-gwclass
# ----------------------------------------

uninstall_gateway_api_gwclass() {
    log_info "Deleting GatewayClass '${GATEWAYCLASS_NAME}'..."
    kubectl delete gatewayclass "${GATEWAYCLASS_NAME}" --ignore-not-found=true --force --grace-period=0 2>/dev/null || true
    log_success "GatewayClass '${GATEWAYCLASS_NAME}' deleted"
}

install_gateway_api_gwclass() {
    if kubectl get gatewayclass "${GATEWAYCLASS_NAME}" &>/dev/null; then
        if [ "$REINSTALL" = false ]; then
            log_info "GatewayClass '${GATEWAYCLASS_NAME}' already exists. Use --reinstall to recreate."
            return 0
        else
            log_info "Recreating GatewayClass '${GATEWAYCLASS_NAME}'..."
            uninstall_gateway_api_gwclass
        fi
    fi

    log_info "Creating GatewayClass '${GATEWAYCLASS_NAME}'..."
    cat <<EOF | kubectl apply -f -
apiVersion: gateway.networking.k8s.io/v1
kind: GatewayClass
metadata:
  name: ${GATEWAYCLASS_NAME}
spec:
  controllerName: ${CONTROLLER_NAME}
EOF

    log_success "GatewayClass '${GATEWAYCLASS_NAME}' created successfully!"
}

# ----------------------------------------
# CLI/Component: gateway-api-gw
# ----------------------------------------

uninstall_gateway_api_gw() {
    log_info "Deleting KServe Gateway '${GATEWAY_NAME}' in namespace '${GATEWAY_NAMESPACE}'..."
    kubectl delete gateway "${GATEWAY_NAME}" -n "${GATEWAY_NAMESPACE}" --ignore-not-found=true --force --grace-period=0 2>/dev/null || true
    log_success "KServe Gateway '${GATEWAY_NAME}' deleted"
}

install_gateway_api_gw() {
    create_or_skip_namespace "${GATEWAY_NAMESPACE}"

    if kubectl get gateway "${GATEWAY_NAME}" -n "${GATEWAY_NAMESPACE}" &>/dev/null; then
        if [ "$REINSTALL" = false ]; then
            log_info "KServe Gateway '${GATEWAY_NAME}' already exists in namespace '${GATEWAY_NAMESPACE}'. Use --reinstall to recreate."
            return 0
        else
            log_info "Recreating KServe Gateway '${GATEWAY_NAME}'..."
            uninstall_gateway_api_gw
        fi
    fi

    log_info "Creating KServe Gateway '${GATEWAY_NAME}' in namespace '${GATEWAY_NAMESPACE}'..."
    cat <<EOF | kubectl apply -f -
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata:
  name: ${GATEWAY_NAME}
  namespace: ${GATEWAY_NAMESPACE}
spec:
  gatewayClassName: ${GATEWAYCLASS_NAME}
  listeners:
    - name: http
      protocol: HTTP
      port: 80
      allowedRoutes:
        namespaces:
          from: All
  infrastructure:
    labels:
      serving.kserve.io/gateway: ${GATEWAY_NAME}
EOF

    log_success "KServe Gateway '${GATEWAY_NAME}' created successfully!"
}

# ----------------------------------------
# CLI/Component: lws-operator
# ----------------------------------------

uninstall_lws_operator() {
    log_info "Uninstalling LeaderWorkerSet (LWS)..."
    kubectl delete -f "https://github.com/kubernetes-sigs/lws/releases/download/${LWS_VERSION}/manifests.yaml" --ignore-not-found=true 2>/dev/null || true
    log_success "LWS uninstalled"
}

install_lws_operator() {
    if kubectl get deployment lws-controller-manager -n lws-system &>/dev/null; then
        if [ "$REINSTALL" = false ]; then
            log_info "LWS is already installed. Use --reinstall to reinstall."
            return 0
        else
            log_info "Reinstalling LWS..."
            uninstall_lws_operator
        fi
    fi

    log_info "Installing LWS ${LWS_VERSION}..."
    kubectl apply --server-side -f "https://github.com/kubernetes-sigs/lws/releases/download/${LWS_VERSION}/manifests.yaml"

    log_success "Successfully installed LWS ${LWS_VERSION}"

    wait_for_pods "lws-system" "control-plane=controller-manager" "300s"

    log_success "LWS is ready!"
}

# ----------------------------------------
# CLI/Component: kserve-helm
# ----------------------------------------

uninstall_kserve_helm() {
    log_info "Uninstalling KServe..."
    if helm list -n "${KSERVE_NAMESPACE}" 2>/dev/null | grep -q "${RUNTIME_CONFIG_CHART_NAME}"; then
        helm uninstall "${RUNTIME_CONFIG_CHART_NAME}" -n "${KSERVE_NAMESPACE}"
        log_success "Successfully uninstalled Runtimes/LLMISVC configs"
    fi

    local all_charts=("${RESOURCE_CHARTS[@]}" "${CRD_CHARTS[@]}")
    if [ ${#all_charts[@]} -gt 0 ]; then
        log_info "Uninstalling charts: ${all_charts[*]}"
    else
        log_info "No charts to uninstall"
        return 0
    fi

    for ((i=${#RESOURCE_CHARTS[@]}-1; i>=0; i--)); do
        local chart="${RESOURCE_CHARTS[$i]}"
        log_info "Uninstalling ${chart}..."
        helm uninstall "${chart}" -n "${KSERVE_NAMESPACE}" 2>/dev/null || true
    done

    # Then uninstall CRD charts (reverse order)
    for ((i=${#CRD_CHARTS[@]}-1; i>=0; i--)); do
        local chart="${CRD_CHARTS[$i]}"
        log_info "Uninstalling ${chart}..."
        helm uninstall "${chart}" -n "${KSERVE_NAMESPACE}" 2>/dev/null || true
    done

    log_success "KServe charts uninstalled"
}

install_kserve_helm() {
    build_helm_config_args() {
        local -a config_args=()

        # Update deployment mode if needed
        if [ "${DEPLOYMENT_MODE}" = "Standard" ] || [ "${DEPLOYMENT_MODE}" = "RawDeployment" ]; then
            log_info "Adding deployment mode configuration: ${DEPLOYMENT_MODE}"
            config_args+=(--set "kserve.controller.deploymentMode=${DEPLOYMENT_MODE}")
        fi

        # Enable Gateway API for KServe(ISVC) if needed
        if [ "${GATEWAY_NETWORK_LAYER}" != "false" ] && ! is_positive "${ENABLE_LLMISVC}"; then
            log_info "Adding Gateway API configuration: enableGatewayApi=true, ingressClassName=${GATEWAY_NETWORK_LAYER}"
            config_args+=(--set "kserve.controller.gateway.ingressGateway.enableGatewayApi=true")
            config_args+=(--set "kserve.controller.gateway.ingressGateway.className=${GATEWAY_NETWORK_LAYER}")
        fi

        if is_positive "${ENABLE_LOCALMODEL}"; then
            config_args+=(--set "kserve.localmodel.enabled=true")
            config_args+=(--set "kserve.localmodel.defaultJobImage=kserve/storage-initializer")
            config_args+=(--set "kserve.localmodel.defaultJobImageTag=${KSERVE_VERSION}")
            config_args+=(--set "kserve.kernelcache.enabled=true")
            config_args+=(--set "kserve.kernelcache.mcvImage=kserve/kserve-mcv")
            config_args+=(--set "kserve.kernelcache.mcvTag=${KSERVE_VERSION}-minimal")
        fi
        # Add custom configurations if provided
        if [ -n "${KSERVE_CUSTOM_ISVC_CONFIGS}" ]; then
            log_info "Adding custom configurations: ${KSERVE_CUSTOM_ISVC_CONFIGS}"
            IFS='|' read -ra custom_configs <<< "${KSERVE_CUSTOM_ISVC_CONFIGS}"
            for config in "${custom_configs[@]}"; do
                config_args+=(--set "${config}")
            done
        fi

        # Only print if array has elements
        if [ ${#config_args[@]} -gt 0 ]; then
            printf '%s\n' "${config_args[@]}"
        fi
    }

    if [ ${#RESOURCE_CHARTS[@]} -eq 0 ] && [ ${#CRD_CHARTS[@]} -eq 0 ]; then
        log_error "No charts selected for installation. Please enable at least one component (ENABLE_KSERVE, ENABLE_LLMISVC, or ENABLE_LOCALMODEL)."
        exit 1
    fi

    if [ ${#RESOURCE_CHARTS[@]} -gt 0 ]; then
        local main_chart="${RESOURCE_CHARTS[0]}"
        # Use exact match for helm release name to avoid partial matches
        if helm list -n "${KSERVE_NAMESPACE}" -q 2>/dev/null | grep -x "${main_chart}" &>/dev/null; then
            if ! is_positive "$REINSTALL"; then
                if is_positive "$FORCE_UPGRADE"; then
                    log_info "Force upgrading KServe..."
                else
                    log_info "KServe is already installed. Use --reinstall to reinstall or --force-upgrade to upgrade."
                    return 0
                fi
            else
                log_info "Reinstalling KServe..."
                uninstall_kserve_helm
            fi
        fi
    fi

    # Determine chart repository
    local CHART_REPO="oci://ghcr.io/kserve/charts"
    if is_positive "${USE_LOCAL_CHARTS}"; then
        CHART_REPO="${CHARTS_DIR}"
        log_info "Installing KServe using local charts..."
        log_info "📍 Using local charts from ${CHARTS_DIR}/"
    else
        log_info "Installing KServe ${KSERVE_VERSION} from OCI registry..."
    fi

    # Build chart version flag (only for remote charts, skip for 'latest')
    local VERSION_FLAG=""
    if ! is_positive "${USE_LOCAL_CHARTS}"; then
        VERSION_FLAG="--version ${KSERVE_VERSION}"
    fi

    # Install CRD charts
    for chart in "${CRD_CHARTS[@]}"; do
        log_info "Installing ${chart}..."
        helm upgrade -i "${chart}" "${CHART_REPO}/${chart}" \
            --namespace "${KSERVE_NAMESPACE}" \
            --create-namespace \
            --wait \
            ${VERSION_FLAG} \
            ${SHARED_EXTRA_ARGS}
    done

    # Build configuration arguments for KServe/LLMIsvc
    readarray -t helm_config_args < <(build_helm_config_args)

    # Adopt any pre-existing GIE CRDs into the llmisvc-resources Helm release
    if is_positive "${ENABLE_LLMISVC}"; then
        adopt_existing_crds_for_release "kserve-llmisvc-resources" "${KSERVE_NAMESPACE}" "${GIE_CRDS[@]}"
    fi

    # Install resource charts
    for i in "${!RESOURCE_CHARTS[@]}"; do
        local chart="${RESOURCE_CHARTS[$i]}"
        local extra_args="${RESOURCE_EXTRA_ARGS_LIST[$i]}"

        # Apply config args only to kserve-resources chart (InferenceService configs)
        local -a extra_helm_args=()
        if [[ "${chart}" == "kserve-resources" ]]; then
            extra_helm_args=("${helm_config_args[@]}")
        fi

        log_info "Installing ${chart}..."
        for attempt in 1 2; do
            if helm upgrade -i "${chart}" "${CHART_REPO}/${chart}" \
                --namespace "${KSERVE_NAMESPACE}" \
                --create-namespace \
                --wait \
                ${VERSION_FLAG} \
                --set kserve.version="${KSERVE_VERSION}" \
                ${SHARED_EXTRA_ARGS} \
                ${extra_args} \
                "${extra_helm_args[@]}"; then
                break
            elif [ $attempt -eq 2 ]; then
                log_error "Failed to install/upgrade ${chart} ${KSERVE_VERSION} after 2 attempts"
                exit 1
            fi
            sleep 5
        done
    done

    log_success "Successfully installed KServe"

    # Helm's sortManifestsByKind applies the llmisvc-controller-manager Deployment
    # (a known kind) before cert-manager's Certificate CR (a custom kind, sorted
    # last), so the pod can be scheduled and attempt to mount
    # llmisvc-webhook-server-cert before cert-manager has issued it, hitting
    # FailedMount and kubelet's mount-retry backoff. Wait for the Certificate to
    # be issued and restart the deployment to reset that backoff before waiting
    # for it to become ready.
    if is_positive "${ENABLE_LLMISVC}"; then
        log_info "Waiting for llmisvc webhook Certificate to be ready..."
        kubectl wait --for=condition=Ready certificate/llmisvc-serving-cert \
            -n "${KSERVE_NAMESPACE}" --timeout=180s

        log_info "Restarting llmisvc-controller-manager to pick up the freshly-issued cert..."
        kubectl rollout restart deployment/llmisvc-controller-manager -n "${KSERVE_NAMESPACE}"

        # Wait for the NEW ReplicaSet to be fully rolled out. The wait_for_deployment
        # helper below uses --for=condition=Available, which is satisfied by the OLD
        # ReplicaSet's Ready pod during the rolling restart: it returns instantly but
        # does not guarantee the new pod is serving the webhook. The subsequent
        # kserve-runtime-configs install then applies LLMInferenceServiceConfig presets
        # whose validating webhook must authorize each, and can hit the webhook Service
        # before the new pod is a ready endpoint (dial ...:443: connect: connection refused).
        log_info "Waiting for llmisvc-controller-manager rollout to complete..."
        kubectl rollout status deployment/llmisvc-controller-manager \
            -n "${KSERVE_NAMESPACE}" --timeout=300s

        # Additionally wait for the webhook Service to have ready endpoints, covering the
        # window between pod-ready and kube-proxy programming the Service endpoints.
        log_info "Waiting for llmisvc webhook Service endpoints..."
        kubectl wait --for=jsonpath='{.subsets[0].addresses}' \
            endpoints/llmisvc-webhook-server-service \
            -n "${KSERVE_NAMESPACE}" --timeout=60s
        log_info "llmisvc webhook is ready."
    fi

    # Wait for all controller managers to be ready
    log_info "Waiting for KServe controllers to be ready..."
    for deploy in "${TARGET_DEPLOYMENT_NAMES[@]}"; do
        wait_for_deployment "${KSERVE_NAMESPACE}" "${deploy}" "300s"
    done

    log_success "KServe is ready!"

    # Install Runtimes and LLMISVC configs if needed
    if is_positive "${INSTALL_RUNTIMES}" || is_positive "${INSTALL_LLMISVC_CONFIGS}"; then
        log_info "Installing Runtimes(${INSTALL_RUNTIMES}) and LLMISVC configs(${INSTALL_LLMISVC_CONFIGS})..."
        helm upgrade -i ${RUNTIME_CONFIG_CHART_NAME} \
            ${CHART_REPO}/${RUNTIME_CONFIG_CHART_NAME} \
            --namespace "${KSERVE_NAMESPACE}" \
            --create-namespace \
            --wait \
            ${VERSION_FLAG} \
            --set kserve.version="${KSERVE_VERSION}" \
            --set kserve.servingruntime.enabled=${INSTALL_RUNTIMES} \
            --set kserve.llmisvcConfigs.enabled=${INSTALL_LLMISVC_CONFIGS}
        log_success "Successfully installed Runtimes/LLMISVC configs"
    fi
}



#================================================
# Main Installation Logic
#================================================

main() {
    if [ "$UNINSTALL" = true ]; then
        echo "=========================================="
        echo "Uninstalling components..."
        echo "=========================================="
        uninstall_kserve_helm
        uninstall_lws_operator
        uninstall_gateway_api_gw
        uninstall_gateway_api_gwclass
        uninstall_envoy_ai_gateway
        uninstall_envoy_gateway
        uninstall_gateway_api_extension_crd
        uninstall_gateway_api_crd
        uninstall_cert_manager
        uninstall_external_lb
        
        
        echo "=========================================="
        echo "✅ Uninstallation completed!"
        echo "=========================================="
        exit 0
    fi

    echo "=========================================="
    echo "Install KServe LLM InferenceService and all related dependencies using helm."
    echo "=========================================="

    export EMBED_TEMPLATES="true"

    install_helm
    install_yq
    install_external_lb
    install_cert_manager
    install_gateway_api_crd
    install_gateway_api_extension_crd
    install_envoy_gateway
    install_envoy_ai_gateway
    install_gateway_api_gwclass
    install_gateway_api_gw
    install_lws_operator
    (
        set_env_with_priority "ENABLE_LLMISVC" "True" "" ""
        set_env_with_priority "ENABLE_KSERVE" "False" "" "true"
        set_env_with_priority "INSTALL_RUNTIMES" "False" "" ""
        set_env_with_priority "INSTALL_LLMISVC_CONFIGS" "True" "" ""
        determine_shared_resources_config "${INSTALL_MODE}" "${ENABLE_KSERVE}" "${ENABLE_LLMISVC}"
        
        if [ "${SET_KSERVE_VERSION}" != "" ]; then
            log_info "Setting KServe version to ${SET_KSERVE_VERSION}"
            KSERVE_VERSION="${SET_KSERVE_VERSION}"
        fi
        
        # Build chart arrays based on ENABLE_* flags
        # When a specific version is set, override imagePullPolicy to IfNotPresent
        # to match kustomize version-template overlay behavior for dev/test scenarios
        PULL_POLICY_KSERVE=""
        PULL_POLICY_LLMISVC=""
        PULL_POLICY_LOCALMODEL=""
        if [ -n "${SET_KSERVE_VERSION}" ]; then
            PULL_POLICY_KSERVE="--set kserve.controller.imagePullPolicy=IfNotPresent"
            PULL_POLICY_LLMISVC="--set kserve.llmisvc.controller.imagePullPolicy=IfNotPresent"
            PULL_POLICY_LOCALMODEL="--set kserve.localmodel.controller.imagePullPolicy=IfNotPresent --set kserve.localmodelnode.controller.imagePullPolicy=IfNotPresent --set kserve.kernelcachenode.controller.imagePullPolicy=IfNotPresent"
        fi
        
        if is_positive "${ENABLE_KSERVE}"; then
            log_info "KServe is enabled"
            CRD_CHARTS+=("kserve-crd")
            RESOURCE_CHARTS+=("kserve-resources")
            RESOURCE_EXTRA_ARGS_LIST+=("${KSERVE_EXTRA_ARGS:-} ${PULL_POLICY_KSERVE}")
            TARGET_DEPLOYMENT_NAMES+=("kserve-controller-manager")
        fi
        
        if is_positive "${ENABLE_LLMISVC}"; then
            log_info "LLMIsvc is enabled"
            CRD_CHARTS+=("kserve-llmisvc-crd")
            RESOURCE_CHARTS+=("kserve-llmisvc-resources")
            RESOURCE_EXTRA_ARGS_LIST+=("${LLMISVC_EXTRA_ARGS:-} ${PULL_POLICY_LLMISVC}")
            TARGET_DEPLOYMENT_NAMES+=("llmisvc-controller-manager")
        fi
        
        if is_positive "${ENABLE_LOCALMODEL}"; then
            log_info "LocalModel is enabled"
            CRD_CHARTS+=("kserve-localmodel-crd")
            RESOURCE_CHARTS+=("kserve-localmodel-resources")
            RESOURCE_EXTRA_ARGS_LIST+=("${LOCALMODEL_EXTRA_ARGS:-} ${PULL_POLICY_LOCALMODEL}")
            TARGET_DEPLOYMENT_NAMES+=("kserve-localmodel-controller-manager")
        fi

        install_kserve_helm
    )

    echo "=========================================="
    echo "✅ Installation completed successfully!"
    echo "=========================================="
}



main "$@"
