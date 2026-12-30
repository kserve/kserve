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

# Install LocalModel and all related dependencies with manifests included in the script.
#
# AUTO-GENERATED from: localmodel-full-install-with-manifests.definition
# DO NOT EDIT MANUALLY
#
# To regenerate:
#   ./scripts/generate-install-script.py localmodel-full-install-with-manifests.definition
#
# Usage: localmodel-full-install-with-manifests.sh [--reinstall|--uninstall]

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
RELEASE="false"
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
KEDA_VERSION=2.20.2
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

SET_KSERVE_VERSION="${SET_KSERVE_VERSION:-}"
SET_KSERVE_REGISTRY="${SET_KSERVE_REGISTRY:-}"
ENABLE_KSERVE="${ENABLE_KSERVE:-${KSERVE:-true}}"
ENABLE_LLMISVC="${ENABLE_LLMISVC:-${LLMISVC:-false}}"
ENABLE_LOCALMODEL="${ENABLE_LOCALMODEL:-${LOCALMODEL:-false}}"
KSERVE_OVERLAY_DIR="${KSERVE_OVERLAY_DIR:-}"
USE_LOCAL_CONFIGMAP="${USE_LOCAL_CONFIGMAP:-false}"
KSERVE_INSTALLED="${KSERVE_INSTALLED:-0}"
LLMISVC_INSTALLED="${LLMISVC_INSTALLED:-0}"
INSTALL_RUNTIMES="${INSTALL_RUNTIMES:-${ENABLE_KSERVE:-false}}"
INSTALL_LLMISVC_CONFIGS="${INSTALL_LLMISVC_CONFIGS:-${ENABLE_LLMISVC:-false}}"
FORCE_UPGRADE="${FORCE_UPGRADE:-false}"
USE_CUSTOM_MANIFESTS="${USE_CUSTOM_MANIFESTS:-false}"
UPDATE_CONFIGMAP_IMAGES="${UPDATE_CONFIGMAP_IMAGES:-true}"
KSERVE_INSTALL_CI="${KSERVE_INSTALL_CI:-false}"
TARGET_CONFIG_ROOT_DIR=${REPO_ROOT}
TEMP_TARGET_CONFIG_DIR="${TEMP_TARGET_CONFIG_DIR:-/tmp/kserve_customization}"
TARGET_CRD_DIRS=()
TARGET_DEPLOYMENT_NAMES=()
TARGET_OVERLAY_DIRS=()
TARGET_CRDS_TO_VERIFY=()

#================================================
# Template Functions (EMBED_TEMPLATES MODE)
#================================================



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

    local temp_dir=$(mktemp -d)
    local temp_file="${temp_dir}/${archive_name}"

    if command -v wget &>/dev/null; then
        wget -q "${download_url}" -O "${temp_file}"
    elif command -v curl &>/dev/null; then
        curl -sL "${download_url}" -o "${temp_file}"
    else
        log_error "Neither wget nor curl is available" >&2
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
# CLI/Component: kustomize
# ----------------------------------------



install_kustomize() {
    local os=$(detect_os)
    local arch=$(detect_arch)
    local archive_name="kustomize_${KUSTOMIZE_VERSION}_${os}_${arch}.tar.gz"
    local download_url="https://github.com/kubernetes-sigs/kustomize/releases/download/kustomize%2F${KUSTOMIZE_VERSION}/${archive_name}"

    log_info "Installing Kustomize ${KUSTOMIZE_VERSION} for ${os}/${arch}..."

    if [[ -x "${BIN_DIR}/kustomize" ]]; then
        local current_version=$("${BIN_DIR}/kustomize" version 2>/dev/null | awk 'match($0, /v[0-9.]+/) {print substr($0, RSTART, RLENGTH)}')
        if [[ -n "$current_version" ]] && version_gte "$current_version" "$KUSTOMIZE_VERSION"; then
            log_info "Kustomize ${current_version} is already installed in ${BIN_DIR} (>= ${KUSTOMIZE_VERSION})"
            return 0
        fi
        [[ -n "$current_version" ]] && log_info "Upgrading Kustomize from ${current_version} to ${KUSTOMIZE_VERSION}..."
    fi

    local temp_dir=$(mktemp -d)
    local temp_file="${temp_dir}/${archive_name}"

    if command -v wget &>/dev/null; then
        wget -q "${download_url}" -O "${temp_file}"
    elif command -v curl &>/dev/null; then
        curl -sL "${download_url}" -o "${temp_file}"
    else
        log_error "Neither wget nor curl is available" >&2
        rm -rf "${temp_dir}"
        exit 1
    fi

    tar -xzf "${temp_file}" -C "${temp_dir}"

    local binary_path="${temp_dir}/kustomize"

    if [[ ! -f "${binary_path}" ]]; then
        log_error "kustomize binary not found in archive" >&2
        rm -rf "${temp_dir}"
        exit 1
    fi

    chmod +x "${binary_path}"

    if [[ -w "${BIN_DIR}" ]]; then
        mv "${binary_path}" "${BIN_DIR}/kustomize"
    else
        sudo mv "${binary_path}" "${BIN_DIR}/kustomize"
    fi

    rm -rf "${temp_dir}"

    log_success "Successfully installed Kustomize ${KUSTOMIZE_VERSION} to ${BIN_DIR}/kustomize"
    "${BIN_DIR}/kustomize" version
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

    local temp_file=$(mktemp)

    if command -v wget &>/dev/null; then
        wget -q "${download_url}" -O "${temp_file}"
    elif command -v curl &>/dev/null; then
        curl -sL "${download_url}" -o "${temp_file}"
    else
        log_info "Neither wget nor curl is available" >&2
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
# CLI/Component: kserve-kustomize
# ----------------------------------------

uninstall_kserve_kustomize() {
    log_info "Uninstalling KServe..."

    # EMBED_MANIFESTS: use embedded manifests
    if is_positive "$EMBED_MANIFESTS"; then
        if type uninstall_kserve_manifest &>/dev/null; then
            uninstall_kserve_manifest
        else
            log_error "EMBED_MANIFESTS enabled but uninstall_kserve_manifest function not found"
            log_error "This script should be called from a generated installation script"
            exit 1
        fi
    else
        # Uninstall Runtimes and LLMISVC configs first
        if is_positive "${INSTALL_RUNTIMES}"; then
            log_info "Uninstalling ClusterServingRuntimes..."
            kubectl delete -k config/runtimes --force --grace-period=0 2>/dev/null || true
        fi
        if is_positive "${INSTALL_LLMISVC_CONFIGS}"; then
            log_info "Uninstalling LLMISVC configs..."
            kubectl delete -k config/llmisvcconfig --force --grace-period=0 2>/dev/null || true
        fi

        # Uninstall overlay resources in reverse order
        for ((i=${#TARGET_OVERLAY_DIRS[@]}-1; i>=0; i--)); do
            log_info "Uninstalling resources from ${TARGET_OVERLAY_DIRS[$i]}..."
            kustomize build "${TARGET_OVERLAY_DIRS[$i]}" | kubectl delete -f - --force --grace-period=0 2>/dev/null || true
        done

        # Uninstall CRDs in reverse order
        for ((i=${#TARGET_CRD_DIRS[@]}-1; i>=0; i--)); do
            log_info "Uninstalling CRDs from ${TARGET_CRD_DIRS[$i]}..."
            kustomize build "${TARGET_CRD_DIRS[$i]}" | kubectl delete -f - --force --grace-period=0 2>/dev/null || true
        done
    fi

    kubectl delete all --all -n "${KSERVE_NAMESPACE}" --force --grace-period=0 2>/dev/null || true
    kubectl delete namespace "${KSERVE_NAMESPACE}" --wait=true --timeout=60s --force --grace-period=0 2>/dev/null || true
    log_success "KServe uninstalled"
}

install_kserve_kustomize() {
    # Determine installation status
    determine_shared_resources_config "${INSTALL_MODE}" "${ENABLE_KSERVE}" "${ENABLE_LLMISVC}"

    # Check if already installed
    local already_installed=false
    if [ "${KSERVE_INSTALLED}" = "1" ] || [ "${LLMISVC_INSTALLED}" = "1" ]; then
        already_installed=true
    fi

    if [ "${already_installed}" = "true" ]; then
        if ! is_positive "$REINSTALL"; then
            if is_positive "$FORCE_UPGRADE"; then
                log_info "Force upgrading KServe..."
            else
                log_info "KServe is already installed. Use --reinstall to reinstall or --force-upgrade to upgrade."
                return 0
            fi
        else
            log_info "Reinstalling KServe..."
            uninstall_kserve_kustomize
        fi
    fi

    # EMBED_MANIFESTS: use embedded manifests from generated script
    if is_positive "$EMBED_MANIFESTS"; then
        log_info "Installing KServe using embedded manifests..."

        # Call manifest functions (these should be available in generated script)
        if type install_kserve_manifest &>/dev/null; then
            install_kserve_manifest
        else
            log_error "EMBED_MANIFESTS enabled but install_kserve_manifest function not found"
            log_error "This script should be called from a generated installation script"
            exit 1
        fi
    else
        log_info "Installing KServe via Kustomize..."

        # Install CRDs and wait for them
        log_info "Installing KServe CRDs..."
        for i in "${!TARGET_CRD_DIRS[@]}"; do
            crd_dir="${TARGET_CRD_DIRS[$i]}"
            log_info "  - Installing CRDs from ${crd_dir}..."
            kustomize build "${crd_dir}" | kubectl apply --server-side --force-conflicts -f -

            # Collect CRDs to verify
            crds="${TARGET_CRDS_TO_VERIFY[$i]}"
            if [ -n "${crds}" ]; then
                log_info "Waiting for required CRDs..."
                wait_for_crds "60s" ${crds}
            fi
        done

        # Install resources from overlays
        log_info "Installing KServe resources..."
        for i in "${!TARGET_OVERLAY_DIRS[@]}"; do
            overlay_dir="${TARGET_OVERLAY_DIRS[$i]}"

            # Install overlay
            log_info "  - Installing resources from ${overlay_dir}..."
            kustomize build "${overlay_dir}" | kubectl apply --server-side -f -

            # Wait for corresponding deployment
            if [ ${#TARGET_DEPLOYMENT_NAMES[@]} -gt $i ] && [ -n "${TARGET_DEPLOYMENT_NAMES[$i]}" ]; then
                for d in ${TARGET_DEPLOYMENT_NAMES[$i]}; do
                    wait_for_deployment "${KSERVE_NAMESPACE}" "${d}" "300s"
                done
            fi
        done
    fi

    if ! is_positive "${USE_LOCAL_CONFIGMAP}"; then
        # Build list of config updates
        local config_updates=()

        # Update deployment mode if needed
        if [ "${DEPLOYMENT_MODE}" = "Standard" ] || [ "${DEPLOYMENT_MODE}" = "RawDeployment" ]; then
            log_info "Adding deployment mode update: ${DEPLOYMENT_MODE}"
            config_updates+=("deploy.defaultDeploymentMode=${DEPLOYMENT_MODE}")
        fi

        # Enable Gateway API for KServe(ISVC) if needed
        if [ "${GATEWAY_NETWORK_LAYER}" != "false" ] && ! is_positive "${ENABLE_LLMISVC}"; then
            log_info "Adding Gateway API updates: enableGatewayApi=true, ingressClassName=${GATEWAY_NETWORK_LAYER}"
            config_updates+=("ingress.enableGatewayApi=true")
            config_updates+=("ingress.ingressClassName=${GATEWAY_NETWORK_LAYER}")
        fi
        if is_positive "${ENABLE_LOCALMODEL}"; then
            log_info "Adding LocalModel updates: enabled=true, kernelCache.enabled=true, defaultJobImage=kserve/storage-initializer:${KSERVE_VERSION}"
            config_updates+=("localModel.enabled=true")
            config_updates+=("kernelCache.enabled=true")
            config_updates+=("localModel.defaultJobImage=kserve/storage-initializer:${KSERVE_VERSION}")
            config_updates+=("mcvImage=kserve/kserve-mcv:${KSERVE_VERSION}-minimal")
        fi
        # Add custom configurations if provided
        if [ -n "${KSERVE_CUSTOM_ISVC_CONFIGS}" ]; then
            log_info "Adding custom configurations: ${KSERVE_CUSTOM_ISVC_CONFIGS}"
            IFS='|' read -ra custom_configs <<< "${KSERVE_CUSTOM_ISVC_CONFIGS}"
            config_updates+=("${custom_configs[@]}")
        fi

        # Apply all config updates at once if there are any
        if [ ${#config_updates[@]} -gt 0 ]; then
            log_info "Applying ${#config_updates[@]} configuration update(s):"
            for update in "${config_updates[@]}"; do
                log_info "  - ${update}"
            done
            update_isvc_config "${config_updates[@]}"
            for i in "${!TARGET_OVERLAY_DIRS[@]}"; do
                if [ ${#TARGET_DEPLOYMENT_NAMES[@]} -gt $i ] && [ -n "${TARGET_DEPLOYMENT_NAMES[$i]}" ]; then
                    for d in ${TARGET_DEPLOYMENT_NAMES[$i]}; do
                        wait_for_deployment "${KSERVE_NAMESPACE}" "${d}" "300s"
                    done
                fi
            done
            log_success "KServe configuration updated"
        else
            if is_positive "${ENABLE_LLMISVC}" && ! is_positive "${ENABLE_KSERVE}"; then
                log_info "No configuration updates needed for LLMISVC (GATEWAY_NETWORK_LAYER=${GATEWAY_NETWORK_LAYER})"
            else
                log_info "No configuration updates needed (DEPLOYMENT_MODE=${DEPLOYMENT_MODE}, GATEWAY_NETWORK_LAYER=${GATEWAY_NETWORK_LAYER})"
            fi
        fi
    fi
    # Final Check:Wait for controller manager to be ready
    for deployment in $(kubectl get deployments -n "${KSERVE_NAMESPACE}" -o jsonpath='{.items[*].metadata.name}' 2>/dev/null); do
        if echo "$deployment" | grep -q controller-manager; then
            log_info "Waiting for deployment: $deployment"
            wait_for_deployment "${KSERVE_NAMESPACE}" "$deployment" "300s"
        fi
    done
    log_success "KServe is ready!"

    # Wait for kserve webhook endpoint to be ready
    sleep 2

    if is_positive "${INSTALL_RUNTIMES}"; then
        log_info "Installing ClusterServingRuntimes..."
        if [ $EMBED_MANIFESTS = "true" ]; then
            create_kserve_runtime_manifests
        else
            retry_command 3 5 kubectl apply --server-side=true -k "${RUNTIMES_DIR}"
        fi
    fi

    if is_positive "${INSTALL_LLMISVC_CONFIGS}"; then
        log_info "Installing LLMISVC configs..."
         if [ $EMBED_MANIFESTS = "true" ]; then
            create_kserve_llmisvcconfig_manifests
        else
            retry_command 3 5 kubectl apply --server-side=true -k "${REPO_ROOT}/config/llmisvcconfig"
        fi
    fi

    # Cleanup temporary manifests after all resources are installed
    if is_positive "${USE_CUSTOM_MANIFESTS}"; then
        rm -rf "${TEMP_TARGET_CONFIG_DIR}"
        log_info "Customized KServe config directory cleaned up"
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
        uninstall_kserve_manifest
        uninstall_cert_manager
        
        
        
        echo "=========================================="
        echo "✅ Uninstallation completed!"
        echo "=========================================="
        exit 0
    fi

    echo "=========================================="
    echo "Install LocalModel and all related dependencies with manifests included in the script."
    echo "=========================================="

    export EMBED_TEMPLATES="true"
    export EMBED_MANIFESTS="true"
    export INSTALL_MODE="kustomize"

    install_helm
    install_kustomize
    install_yq
    install_cert_manager
    (
        set_env_with_priority "ENABLE_LLMISVC" "False" "" ""
        set_env_with_priority "ENABLE_KSERVE" "False" "" ""
        set_env_with_priority "ENABLE_LOCALMODEL" "True" "" ""
        set_env_with_priority "INSTALL_RUNTIMES" "False" "" ""
        set_env_with_priority "INSTALL_LLMISVC_CONFIGS" "False" "" ""
        KSERVE_CRDS="inferenceservices.serving.kserve.io servingruntimes.serving.kserve.io clusterservingruntimes.serving.kserve.io inferencegraphs.serving.kserve.io trainedmodels.serving.kserve.io"
        LLMISVC_CRDS="llminferenceservices.serving.kserve.io llminferenceserviceconfigs.serving.kserve.io"
        LOCALMODEL_CRDS="localmodelcaches.serving.kserve.io localmodelnodegroups.serving.kserve.io localmodelnodes.serving.kserve.io"
        KERNELCACHE_CRDS="kernelcaches.serving.kserve.io kernelcachecaptures.serving.kserve.io kernelcachenodes.serving.kserve.io kernelcachenodegroups.serving.kserve.io"
        
        # Override KSERVE_VERSION if SET_KSERVE_VERSION is provided
        if [ -n "${SET_KSERVE_VERSION}" ]; then
            KSERVE_VERSION="${SET_KSERVE_VERSION}"
        fi
        
        # Copy config folder to  if version/registry override is needed
        if ! is_positive "$EMBED_MANIFESTS" && [ -z "${KSERVE_OVERLAY_DIR}" ] && ([ -n "${SET_KSERVE_VERSION}" ] || [ -n "${SET_KSERVE_REGISTRY}" ]); then
            # Clean up temporary config directory if it exists
            if [ -d "${TEMP_TARGET_CONFIG_DIR}" ]; then
                rm -rf ${TEMP_TARGET_CONFIG_DIR}
            fi
            mkdir -p ${TEMP_TARGET_CONFIG_DIR}
            cp -r ${REPO_ROOT}/config ${TEMP_TARGET_CONFIG_DIR}/config
            TARGET_CONFIG_ROOT_DIR="${TEMP_TARGET_CONFIG_DIR}"
        
            FIND_PRUNE=()
            if ! is_positive "${UPDATE_CONFIGMAP_IMAGES}"; then
                FIND_PRUNE+=( ! -path '*/configmap/*' )
            fi
        
            # Update image registry if SET_KSERVE_REGISTRY is provided
            if [ -n "${SET_KSERVE_REGISTRY}" ]; then
                find "${TARGET_CONFIG_ROOT_DIR}/config" -type f -name "*.yaml" \
                    "${FIND_PRUNE[@]}" \
                    -exec sed -i \
                    -e "s|\"image\": \"kserve/|\"image\": \"${SET_KSERVE_REGISTRY}/|g" \
                    -e "s|image: kserve/|image: ${SET_KSERVE_REGISTRY}/|g" \
                    -e "s|image: ko://github.com/kserve/|image: ${SET_KSERVE_REGISTRY}/|g" {} \;
            fi
            # Update image version if SET_KSERVE_VERSION is provided
            if [ -n "${SET_KSERVE_VERSION}" ]; then
                find "${TARGET_CONFIG_ROOT_DIR}/config" -type f -name "*.yaml" \
                    "${FIND_PRUNE[@]}" \
                    -exec sed -i \
                -e "s/:latest/:${SET_KSERVE_VERSION}/g" {} \;
            fi
        
            # Customized images are loaded onto the node, not pushed to a registry, so
            # force IfNotPresent to avoid registry pulls for locally-built image tags.
            if is_positive ${KSERVE_INSTALL_CI}; then
                find "${TARGET_CONFIG_ROOT_DIR}/config" -type f -name "*.yaml" \
                    "${FIND_PRUNE[@]}" \
                    -exec sed -i \
                    -e "s/imagePullPolicy: Always/imagePullPolicy: IfNotPresent/g" {} \;
            fi
            USE_CUSTOM_MANIFESTS="true"
        fi
        
        KSERVE_CONFIG_DIR="${TARGET_CONFIG_ROOT_DIR}/config/overlays/standalone/kserve"
        LLMISVC_CONFIG_DIR="${TARGET_CONFIG_ROOT_DIR}/config/overlays/standalone/llmisvc"
        LOCALMODEL_CONFIG_DIR="${TARGET_CONFIG_ROOT_DIR}/config/overlays/addons/localmodel"
        RUNTIMES_DIR="${TARGET_CONFIG_ROOT_DIR}/config/runtimes"
        
        if [ -n "${KSERVE_OVERLAY_DIR}" ]; then
            TARGET_OVERLAY_DIRS+=("${REPO_ROOT}/config/overlays/${KSERVE_OVERLAY_DIR}")
            if [ "${KSERVE_OVERLAY_DIR}" == "test" ]; then
                # Auto-enable localmodel for test overlay
                ENABLE_LOCALMODEL="true"
        
                # Update test overlay image tags if version is set
                if [ -n "${SET_KSERVE_VERSION}" ]; then
                    log_info "Updating test overlay image tags to ${SET_KSERVE_VERSION}..."
                    sed -i -e "s/latest/${SET_KSERVE_VERSION}/g" config/overlays/test/configmap/inferenceservice.yaml
                    sed -i -e "s/latest/${SET_KSERVE_VERSION}/g" config/overlays/test/clusterresources/kustomization.yaml
                fi
        
                TARGET_CRD_DIRS+=("${REPO_ROOT}/config/crd/full")
                TARGET_CRD_DIRS+=("${REPO_ROOT}/config/crd/full/localmodel")
                TARGET_CRD_DIRS+=("${REPO_ROOT}/config/crd/full/kernelcache")
                TARGET_CRDS_TO_VERIFY+=("${KSERVE_CRDS}")
                TARGET_CRDS_TO_VERIFY+=("${LOCALMODEL_CRDS}")
                TARGET_CRDS_TO_VERIFY+=("${KERNELCACHE_CRDS}")
                test_overlay_deployments="kserve-controller-manager kserve-localmodel-controller-manager"
                if is_positive "${ENABLE_LLMISVC}"; then
                    TARGET_CRD_DIRS+=("${REPO_ROOT}/config/crd/full/llmisvc")
                    TARGET_CRDS_TO_VERIFY+=("${LLMISVC_CRDS}")
                    test_overlay_deployments+=" llmisvc-controller-manager"
                fi
                TARGET_DEPLOYMENT_NAMES+=("${test_overlay_deployments}")
            elif [ "${KSERVE_OVERLAY_DIR}" == "test-modelcache" ]; then
                ENABLE_LOCALMODEL="true"
                ENABLE_LLMISVC="true"
                INSTALL_LLMISVC_CONFIGS="true"
        
                TARGET_CRD_DIRS+=("${REPO_ROOT}/config/crd/full")
                TARGET_CRD_DIRS+=("${REPO_ROOT}/config/crd/full/localmodel")
                TARGET_CRD_DIRS+=("${REPO_ROOT}/config/crd/full/kernelcache")
                TARGET_CRD_DIRS+=("${REPO_ROOT}/config/crd/full/llmisvc")
                TARGET_CRDS_TO_VERIFY+=("${KSERVE_CRDS}")
                TARGET_CRDS_TO_VERIFY+=("${LOCALMODEL_CRDS}")
                TARGET_CRDS_TO_VERIFY+=("${KERNELCACHE_CRDS}")
                TARGET_CRDS_TO_VERIFY+=("${LLMISVC_CRDS}")
                TARGET_DEPLOYMENT_NAMES+=("kserve-controller-manager kserve-localmodel-controller-manager llmisvc-controller-manager")
            elif [ "${KSERVE_OVERLAY_DIR}" == "test-llmisvc" ]; then
                # Update test-llmisvc overlay image tags if version is set
                if [ -n "${SET_KSERVE_VERSION}" ]; then
                    log_info "Updating test-llmisvc overlay image tags to ${SET_KSERVE_VERSION}..."
                    sed -i -e "s/latest/${SET_KSERVE_VERSION}/g" config/overlays/test-llmisvc/llmisvc_image_patch.yaml
                    sed -i -e "s/latest/${SET_KSERVE_VERSION}/g" config/configmap/inferenceservice.yaml
                fi
                TARGET_CRD_DIRS+=("${REPO_ROOT}/config/crd/full/llmisvc")
                TARGET_CRDS_TO_VERIFY+=("${LLMISVC_CRDS}")
                TARGET_DEPLOYMENT_NAMES+=("llmisvc-controller-manager")
            elif [ "${KSERVE_OVERLAY_DIR}" == "temp" ]; then
                RUNTIMES_DIR="${REPO_ROOT}/config/overlays/temp/cluster-resources"
                if is_positive "${ENABLE_KSERVE}"; then
                    TARGET_CRD_DIRS+=("${REPO_ROOT}/config/crd/full")
                    TARGET_CRDS_TO_VERIFY+=("${KSERVE_CRDS}")
                    TARGET_DEPLOYMENT_NAMES+=("kserve-controller-manager")
                fi
                if is_positive "${ENABLE_LLMISVC}"; then
                    TARGET_CRD_DIRS+=("${REPO_ROOT}/config/crd/full/llmisvc")
                    TARGET_CRDS_TO_VERIFY+=("${LLMISVC_CRDS}")
                    TARGET_DEPLOYMENT_NAMES+=("llmisvc-controller-manager")
                fi
                if is_positive "${ENABLE_LOCALMODEL}"; then
                    TARGET_CRD_DIRS+=("${REPO_ROOT}/config/crd/full/localmodel")
                    TARGET_CRD_DIRS+=("${REPO_ROOT}/config/crd/full/kernelcache")
                    TARGET_CRDS_TO_VERIFY+=("${LOCALMODEL_CRDS}")
                    TARGET_CRDS_TO_VERIFY+=("${KERNELCACHE_CRDS}")
                    TARGET_DEPLOYMENT_NAMES+=("kserve-localmodel-controller-manager")
                fi
            fi
        else
            if is_positive "${ENABLE_KSERVE}"; then
                TARGET_CRD_DIRS+=("${TARGET_CONFIG_ROOT_DIR}/config/crd/full")
                TARGET_CRDS_TO_VERIFY+=("${KSERVE_CRDS}")
                TARGET_DEPLOYMENT_NAMES+=("kserve-controller-manager")
                if [ "${LLMISVC_INSTALLED}" = "1" ]; then
                    KSERVE_CONFIG_DIR="${TARGET_CONFIG_ROOT_DIR}/config/overlays/addons/kserve"
                fi
                TARGET_OVERLAY_DIRS+=("${KSERVE_CONFIG_DIR}")
            fi
        
            if is_positive "${ENABLE_LLMISVC}"; then
                TARGET_CRD_DIRS+=("${TARGET_CONFIG_ROOT_DIR}/config/crd/full/llmisvc")
                TARGET_CRDS_TO_VERIFY+=("${LLMISVC_CRDS}")
                TARGET_DEPLOYMENT_NAMES+=("llmisvc-controller-manager")
                if [ "${KSERVE_INSTALLED}" = "1" ]; then
                    LLMISVC_CONFIG_DIR="${TARGET_CONFIG_ROOT_DIR}/config/overlays/addons/llmisvc"
                fi
                TARGET_OVERLAY_DIRS+=("${LLMISVC_CONFIG_DIR}")
            fi
        
            if is_positive "${ENABLE_LOCALMODEL}"; then
                TARGET_CRD_DIRS+=("${TARGET_CONFIG_ROOT_DIR}/config/crd/full/localmodel")
                TARGET_CRD_DIRS+=("${TARGET_CONFIG_ROOT_DIR}/config/crd/full/kernelcache")
                TARGET_CRDS_TO_VERIFY+=("${LOCALMODEL_CRDS}")
                TARGET_CRDS_TO_VERIFY+=("${KERNELCACHE_CRDS}")
                TARGET_OVERLAY_DIRS+=("${LOCALMODEL_CONFIG_DIR}")
                TARGET_DEPLOYMENT_NAMES+=("kserve-localmodel-controller-manager")
            fi
        fi
        
        # Add ClusterStorageContainer CRD if either KServe or LLMISVC is enabled
        if is_positive "${ENABLE_KSERVE}" || is_positive "${ENABLE_LLMISVC}"; then
            TARGET_CRD_DIRS+=("${REPO_ROOT}/config/crd/full/clusterstoragecontainer")
            TARGET_CRDS_TO_VERIFY+=("clusterstoragecontainers.serving.kserve.io")
        fi

        install_kserve_kustomize
    )

    echo "=========================================="
    echo "✅ Installation completed successfully!"
    echo "=========================================="
}

# ============================================================================
# KServe Manifest Functions (EMBED_MANIFESTS MODE)
# ============================================================================

install_kserve_manifest() {
    log_info "Installing KServe CRDs..."
    get_kserve_crd_manifest | kubectl apply --server-side -f -

    log_info "Installing KServe core components..."
    get_kserve_core_manifest | kubectl apply --server-side -f -

    log_success "KServe CRD and core components installed successfully!"
}

uninstall_kserve_manifest() {
    # Uninstall in reverse order of dependencies
    log_info "Uninstalling KServe LLMISvcConfig manifests..."
    if [ "${LLMISVC:-false}" = "true" ] && type get_kserve_llmisvcconfig_manifests &>/dev/null; then
        get_kserve_llmisvcconfig_manifests | kubectl delete -f - || true
    fi

    log_info "Uninstalling KServe runtime manifests..."
    if [ "${INSTALL_RUNTIMES:-false}" = "true" ] && type get_kserve_runtime_manifests &>/dev/null; then
        get_kserve_runtime_manifests | kubectl delete -f - || true
    fi

    log_info "Uninstalling KServe core components..."
    get_kserve_core_manifest | kubectl delete -f - || true

    log_info "Uninstalling KServe CRDs..."
    get_kserve_crd_manifest | kubectl delete -f - || true

    log_success "KServe manifests uninstalled successfully!"
}

get_kserve_runtime_manifests() {
    cat <<'KSERVE_RUNTIME_MANIFEST_EOF'
apiVersion: serving.kserve.io/v1alpha1
kind: ClusterServingRuntime
metadata:
  annotations:
    serving.kserve.io/server-type: autogluonserver
  name: kserve-autogluonserver
spec:
  annotations:
    prometheus.kserve.io/path: /metrics
    prometheus.kserve.io/port: "8080"
  containers:
  - args:
    - --model_name={{.Name}}
    - --model_dir=/mnt/models
    - --http_port=8080
    image: kserve/autogluonserver:latest
    name: kserve-container
    resources:
      limits:
        cpu: "1"
        memory: 2Gi
      requests:
        cpu: "1"
        memory: 2Gi
    securityContext:
      allowPrivilegeEscalation: false
      capabilities:
        drop:
        - ALL
      privileged: false
      runAsNonRoot: true
  protocolVersions:
  - v1
  - v2
  supportedModelFormats:
  - autoSelect: true
    name: autogluon
    priority: 1
    version: "1"
---
apiVersion: serving.kserve.io/v1alpha1
kind: ClusterServingRuntime
metadata:
  annotations:
    serving.kserve.io/server-type: huggingfaceserver
  name: kserve-huggingfaceserver
spec:
  annotations:
    prometheus.kserve.io/path: /metrics
    prometheus.kserve.io/port: "8080"
  containers:
  - args:
    - --model_name={{.Name}}
    env:
    - name: LMCACHE_USE_EXPERIMENTAL
      value: "True"
    image: kserve/huggingfaceserver:latest
    name: kserve-container
    resources:
      limits:
        cpu: "1"
        memory: 2Gi
      requests:
        cpu: "1"
        memory: 2Gi
    securityContext:
      allowPrivilegeEscalation: false
      capabilities:
        drop:
        - ALL
      privileged: false
      runAsNonRoot: true
    volumeMounts:
    - mountPath: /dev/shm
      name: devshm
  hostIPC: false
  protocolVersions:
  - v2
  - v1
  supportedModelFormats:
  - autoSelect: true
    name: huggingface
    priority: 1
    version: "1"
  volumes:
  - emptyDir:
      medium: Memory
    name: devshm
---
apiVersion: serving.kserve.io/v1alpha1
kind: ClusterServingRuntime
metadata:
  annotations:
    serving.kserve.io/server-type: huggingfaceserver
  name: kserve-huggingfaceserver-multinode
spec:
  annotations:
    prometheus.kserve.io/path: /metrics
    prometheus.kserve.io/port: "8080"
  containers:
  - args:
    - --model_name={{.Name}}
    command:
    - bash
    - -c
    - "export MODEL_DIR_ARG=\"\"\nif [[ ! -z ${MODEL_ID} ]]\nthen\n  export MODEL_DIR_ARG=\"--model_dir=${MODEL_ID}\"\nfi\n\nif
      [[ ! -z ${MODEL_DIR} ]]\nthen\n  export MODEL_DIR_ARG=\"--model_dir=${MODEL_DIR}\"\nfi\n\nexport
      RAY_ADDRESS=${POD_IP}:${RAY_PORT}\nray start --head --disable-usage-stats --include-dashboard
      false \npython ./huggingfaceserver/health_check.py registered_nodes --retries
      200  --probe_name runtime_start\n\npython -m huggingfaceserver ${MODEL_DIR_ARG}
      --tensor-parallel-size=${TENSOR_PARALLEL_SIZE} --pipeline-parallel-size=${PIPELINE_PARALLEL_SIZE}
      $0 $@\n"
    env:
    - name: RAY_PORT
      value: "6379"
    - name: POD_NAMESPACE
      valueFrom:
        fieldRef:
          fieldPath: metadata.namespace
    - name: POD_IP
      valueFrom:
        fieldRef:
          fieldPath: status.podIP
    - name: VLLM_CONFIG_ROOT
      value: /tmp
    - name: HF_HUB_CACHE
      value: /tmp
    image: kserve/huggingfaceserver:latest-gpu
    livenessProbe:
      exec:
        command:
        - bash
        - -c
        - |
          python ./huggingfaceserver/health_check.py registered_node_and_runtime_health --health_check_url http://localhost:8080 --probe_name head_liveness
      failureThreshold: 2
      periodSeconds: 5
      successThreshold: 1
      timeoutSeconds: 15
    name: kserve-container
    readinessProbe:
      exec:
        command:
        - bash
        - -c
        - |
          python ./huggingfaceserver/health_check.py runtime_health --health_check_url http://localhost:8080 --probe_name head_readiness
      failureThreshold: 2
      periodSeconds: 5
      successThreshold: 1
      timeoutSeconds: 15
    resources:
      limits:
        cpu: "4"
        memory: 12Gi
      requests:
        cpu: "2"
        memory: 6Gi
    startupProbe:
      exec:
        command:
        - bash
        - -c
        - |
          python ./huggingfaceserver/health_check.py registered_node_and_runtime_health --health_check_url http://localhost:8080 --probe_name head_startup
      failureThreshold: 40
      initialDelaySeconds: 60
      periodSeconds: 30
      successThreshold: 1
      timeoutSeconds: 30
    volumeMounts:
    - mountPath: /dev/shm
      name: shm
  protocolVersions:
  - v2
  - v1
  supportedModelFormats:
  - autoSelect: true
    name: huggingface
    priority: 2
    version: "1"
  volumes:
  - emptyDir:
      medium: Memory
      sizeLimit: 3Gi
    name: shm
  workerSpec:
    containers:
    - command:
      - bash
      - -c
      - "export RAY_HEAD_ADDRESS=${HEAD_SVC}.${POD_NAMESPACE}.svc.cluster.local:6379\nSECONDS=0\n\nwhile
        true; do              \n  if (( SECONDS <= 240 )); then\n    if ray health-check
        --address \"${RAY_HEAD_ADDRESS}\" > /dev/null 2>&1; then\n      echo \"Ray
        Global Control Service(GCS) is ready.\"\n      break\n    fi\n    echo \"$SECONDS
        seconds elapsed: Waiting for Ray Global Control Service(GCS) to be ready.\"\n
        \ else\n    if ray health-check --address \"${RAY_HEAD_ADDRESS}\"; then\n
        \     echo \"Ray Global Control Service(GCS) is ready. Any error messages
        above can be safely ignored.\"\n      break\n    fi\n    echo \"$SECONDS seconds
        elapsed: Still waiting for Ray Global Control Service(GCS) to be ready.\"\n
        \ fi\n\n  sleep 5\ndone\n\necho \"Attempting to connect to Ray cluster at
        $RAY_HEAD_ADDRESS ...\"\nray start --address=\"${RAY_HEAD_ADDRESS}\" --block\n"
      env:
      - name: POD_NAME
        valueFrom:
          fieldRef:
            fieldPath: metadata.name
      - name: POD_NAMESPACE
        valueFrom:
          fieldRef:
            fieldPath: metadata.namespace
      image: kserve/huggingfaceserver:latest-gpu
      livenessProbe:
        exec:
          command:
          - bash
          - -c
          - |
            export RAY_ADDRESS=${HEAD_SVC}.${POD_NAMESPACE}.svc.cluster.local:6379
            python ./huggingfaceserver/health_check.py registered_nodes --probe_name worker_liveness
        failureThreshold: 2
        periodSeconds: 5
        successThreshold: 1
        timeoutSeconds: 15
      name: worker-container
      resources:
        limits:
          cpu: "4"
          memory: 12Gi
        requests:
          cpu: "2"
          memory: 6Gi
      startupProbe:
        exec:
          command:
          - bash
          - -c
          - |
            export RAY_HEAD_NODE=${HEAD_SVC}.${POD_NAMESPACE}.svc.cluster.local
            export RAY_ADDRESS=${RAY_HEAD_NODE}:6379
            python ./huggingfaceserver/health_check.py registered_node_and_runtime_models --runtime_url http://${RAY_HEAD_NODE}:8080/v1/models --probe_name worker_startup
        failureThreshold: 40
        initialDelaySeconds: 60
        periodSeconds: 30
        successThreshold: 1
        timeoutSeconds: 30
      volumeMounts:
      - mountPath: /dev/shm
        name: shm
    pipelineParallelSize: 1
    tensorParallelSize: 1
    volumes:
    - emptyDir:
        medium: Memory
        sizeLimit: 3Gi
      name: shm
---
apiVersion: serving.kserve.io/v1alpha1
kind: ClusterServingRuntime
metadata:
  annotations:
    serving.kserve.io/server-type: lgbserver
  name: kserve-lgbserver
spec:
  annotations:
    prometheus.kserve.io/path: /metrics
    prometheus.kserve.io/port: "8080"
  containers:
  - args:
    - --model_name={{.Name}}
    - --model_dir=/mnt/models
    - --http_port=8080
    - --nthread=1
    image: kserve/lgbserver:latest
    name: kserve-container
    resources:
      limits:
        cpu: "1"
        memory: 2Gi
      requests:
        cpu: "1"
        memory: 2Gi
    securityContext:
      allowPrivilegeEscalation: false
      capabilities:
        drop:
        - ALL
      privileged: false
      runAsNonRoot: true
  protocolVersions:
  - v1
  - v2
  supportedModelFormats:
  - autoSelect: true
    name: lightgbm
    priority: 1
    version: "4"
---
apiVersion: serving.kserve.io/v1alpha1
kind: ClusterServingRuntime
metadata:
  name: kserve-llm-omni
spec:
  containers:
  - image: docker.io/vllm/vllm-omni:v0.30.0
    name: main
  supportedModelFormats:
  - autoSelect: false
    name: vllm-omni
    version: "1"
---
apiVersion: serving.kserve.io/v1alpha1
kind: ClusterServingRuntime
metadata:
  name: kserve-llm-sglang
spec:
  containers:
  - image: lmsysorg/sglang:v0.5.14
    name: main
  supportedModelFormats:
  - autoSelect: false
    name: sglang
    version: "1"
---
apiVersion: serving.kserve.io/v1alpha1
kind: ClusterServingRuntime
metadata:
  annotations:
    serving.kserve.io/server-type: mlserver
  name: kserve-mlserver
spec:
  annotations:
    prometheus.kserve.io/path: /metrics
    prometheus.kserve.io/port: "8082"
  containers:
  - env:
    - name: MLSERVER_MODEL_IMPLEMENTATION
      value: '{{.Labels.modelClass}}'
    - name: MLSERVER_HTTP_PORT
      value: "8080"
    - name: MLSERVER_GRPC_PORT
      value: "9000"
    - name: MLSERVER_METRICS_PORT
      value: "8082"
    image: docker.io/seldonio/mlserver:1.7.1
    name: kserve-container
    resources:
      limits:
        cpu: "1"
        memory: 2Gi
      requests:
        cpu: "1"
        memory: 2Gi
    securityContext:
      allowPrivilegeEscalation: false
      capabilities:
        drop:
        - ALL
      privileged: false
      runAsNonRoot: true
  protocolVersions:
  - v2
  supportedModelFormats:
  - autoSelect: true
    name: sklearn
    priority: 2
    version: "0"
  - autoSelect: true
    name: sklearn
    priority: 2
    version: "1"
  - autoSelect: true
    name: xgboost
    priority: 2
    version: "1"
  - autoSelect: true
    name: xgboost
    priority: 2
    version: "2"
  - autoSelect: true
    name: lightgbm
    priority: 2
    version: "3"
  - autoSelect: true
    name: lightgbm
    priority: 2
    version: "4"
  - autoSelect: true
    name: mlflow
    priority: 1
    version: "1"
  - autoSelect: true
    name: mlflow
    priority: 1
    version: "2"
---
apiVersion: serving.kserve.io/v1alpha1
kind: ClusterServingRuntime
metadata:
  annotations:
    serving.kserve.io/server-type: paddleserver
  name: kserve-paddleserver
spec:
  annotations:
    prometheus.kserve.io/path: /metrics
    prometheus.kserve.io/port: "8080"
  containers:
  - args:
    - --model_name={{.Name}}
    - --model_dir=/mnt/models
    - --http_port=8080
    image: kserve/paddleserver:latest
    name: kserve-container
    resources:
      limits:
        cpu: "1"
        memory: 2Gi
      requests:
        cpu: "1"
        memory: 2Gi
    securityContext:
      allowPrivilegeEscalation: false
      capabilities:
        drop:
        - ALL
      privileged: false
      runAsNonRoot: true
  protocolVersions:
  - v1
  - v2
  supportedModelFormats:
  - autoSelect: true
    name: paddle
    priority: 1
    version: "2"
---
apiVersion: serving.kserve.io/v1alpha1
kind: ClusterServingRuntime
metadata:
  annotations:
    serving.kserve.io/server-type: pmmlserver
  name: kserve-pmmlserver
spec:
  annotations:
    prometheus.kserve.io/path: /metrics
    prometheus.kserve.io/port: "8080"
  containers:
  - args:
    - --model_name={{.Name}}
    - --model_dir=/mnt/models
    - --http_port=8080
    image: kserve/pmmlserver:latest
    name: kserve-container
    resources:
      limits:
        cpu: "1"
        memory: 2Gi
      requests:
        cpu: "1"
        memory: 2Gi
    securityContext:
      allowPrivilegeEscalation: false
      capabilities:
        drop:
        - ALL
      privileged: false
      runAsNonRoot: true
  protocolVersions:
  - v1
  - v2
  supportedModelFormats:
  - autoSelect: true
    name: pmml
    priority: 1
    version: "3"
  - autoSelect: true
    name: pmml
    priority: 1
    version: "4"
---
apiVersion: serving.kserve.io/v1alpha1
kind: ClusterServingRuntime
metadata:
  annotations:
    serving.kserve.io/server-type: predictiveserver
  name: kserve-predictiveserver
spec:
  annotations:
    prometheus.kserve.io/path: /metrics
    prometheus.kserve.io/port: "8080"
  containers:
  - args:
    - --model_name={{.Name}}
    - --model_dir=/mnt/models
    - --http_port=8080
    - --framework={{.Annotations.modelFormat}}
    - --nthread=1
    image: kserve/predictiveserver:latest
    name: kserve-container
    resources:
      limits:
        cpu: "1"
        memory: 2Gi
      requests:
        cpu: "1"
        memory: 2Gi
    securityContext:
      allowPrivilegeEscalation: false
      capabilities:
        drop:
        - ALL
      privileged: false
      runAsNonRoot: true
  multiModel: false
  protocolVersions:
  - v1
  - v2
  supportedModelFormats:
  - autoSelect: false
    name: sklearn
    priority: 3
    version: "1"
  - autoSelect: false
    name: xgboost
    priority: 3
    version: "2"
  - autoSelect: false
    name: lightgbm
    priority: 3
    version: "4"
---
apiVersion: serving.kserve.io/v1alpha1
kind: ClusterServingRuntime
metadata:
  annotations:
    serving.kserve.io/server-type: sklearnserver
  name: kserve-sklearnserver
spec:
  annotations:
    prometheus.kserve.io/path: /metrics
    prometheus.kserve.io/port: "8080"
  containers:
  - args:
    - --model_name={{.Name}}
    - --model_dir=/mnt/models
    - --http_port=8080
    image: kserve/sklearnserver:latest
    name: kserve-container
    resources:
      limits:
        cpu: "1"
        memory: 2Gi
      requests:
        cpu: "1"
        memory: 2Gi
    securityContext:
      allowPrivilegeEscalation: false
      capabilities:
        drop:
        - ALL
      privileged: false
      runAsNonRoot: true
  protocolVersions:
  - v1
  - v2
  supportedModelFormats:
  - autoSelect: true
    name: sklearn
    priority: 1
    version: "1"
---
apiVersion: serving.kserve.io/v1alpha1
kind: ClusterServingRuntime
metadata:
  annotations:
    serving.kserve.io/server-type: tensorflow-serving
  name: kserve-tensorflow-serving
spec:
  annotations:
    prometheus.kserve.io/path: /metrics
    prometheus.kserve.io/port: "8080"
  containers:
  - args:
    - --model_name={{.Name}}
    - --port=9000
    - --rest_api_port=8080
    - --model_base_path=/mnt/models
    - --rest_api_timeout_in_ms=60000
    command:
    - /usr/bin/tensorflow_model_server
    image: tensorflow/serving:2.6.2
    name: kserve-container
    resources:
      limits:
        cpu: "1"
        memory: 2Gi
      requests:
        cpu: "1"
        memory: 2Gi
    securityContext:
      allowPrivilegeEscalation: false
      capabilities:
        drop:
        - ALL
      privileged: false
      runAsNonRoot: true
      runAsUser: 1000
  protocolVersions:
  - v1
  - grpc-v1
  supportedModelFormats:
  - autoSelect: true
    name: tensorflow
    priority: 2
    version: "1"
  - autoSelect: true
    name: tensorflow
    priority: 2
    version: "2"
---
apiVersion: serving.kserve.io/v1alpha1
kind: ClusterServingRuntime
metadata:
  annotations:
    serving.kserve.io/server-type: torchserve
  name: kserve-torchserve
spec:
  annotations:
    prometheus.kserve.io/path: /metrics
    prometheus.kserve.io/port: "8082"
  containers:
  - args:
    - torchserve
    - --start
    - --model-store=/mnt/models/model-store
    - --ts-config=/mnt/models/config/config.properties
    env:
    - name: TS_SERVICE_ENVELOPE
      value: '{{.Labels.serviceEnvelope}}'
    image: pytorch/torchserve-kfs:0.9.0
    name: kserve-container
    resources:
      limits:
        cpu: "1"
        memory: 2Gi
      requests:
        cpu: "1"
        memory: 2Gi
    securityContext:
      allowPrivilegeEscalation: false
      capabilities:
        drop:
        - ALL
      privileged: false
      runAsNonRoot: true
      runAsUser: 1000
  protocolVersions:
  - v1
  - v2
  - grpc-v2
  supportedModelFormats:
  - autoSelect: true
    name: pytorch
    priority: 2
    version: "1"
---
apiVersion: serving.kserve.io/v1alpha1
kind: ClusterServingRuntime
metadata:
  annotations:
    serving.kserve.io/server-type: tritonserver
  name: kserve-tritonserver
spec:
  annotations:
    prometheus.kserve.io/path: /metrics
    prometheus.kserve.io/port: "8002"
  containers:
  - args:
    - tritonserver
    - --model-store=/mnt/models
    - --grpc-port=9000
    - --http-port=8080
    - --allow-grpc=true
    - --allow-http=true
    image: nvcr.io/nvidia/tritonserver:23.05-py3
    name: kserve-container
    resources:
      limits:
        cpu: "1"
        memory: 2Gi
      requests:
        cpu: "1"
        memory: 2Gi
    securityContext:
      allowPrivilegeEscalation: false
      capabilities:
        drop:
        - ALL
      privileged: false
      runAsNonRoot: true
      runAsUser: 1000
  protocolVersions:
  - v2
  - grpc-v2
  supportedModelFormats:
  - autoSelect: true
    name: tensorrt
    priority: 1
    version: "8"
  - autoSelect: true
    name: tensorflow
    priority: 1
    version: "1"
  - autoSelect: true
    name: tensorflow
    priority: 1
    version: "2"
  - autoSelect: true
    name: onnx
    priority: 1
    version: "1"
  - name: pytorch
    version: "1"
  - autoSelect: true
    name: triton
    priority: 1
    version: "2"
---
apiVersion: serving.kserve.io/v1alpha1
kind: ClusterServingRuntime
metadata:
  annotations:
    serving.kserve.io/server-type: vllmserver
  name: kserve-vllmserver
spec:
  annotations:
    prometheus.kserve.io/path: /metrics
    prometheus.kserve.io/port: "8080"
    serving.kserve.io/kernelcache-supported: "true"
  containers:
  - args:
    - --port=8080
    - --served-model-name={{.Name}}
    - --model=/mnt/models
    - --api-server-count=1
    command:
    - vllm
    - serve
    env:
    - name: LMCACHE_USE_EXPERIMENTAL
      value: "True"
    - name: HF_HOME
      value: /tmp
    - name: VLLM_CONFIG_ROOT
      value: /tmp
    - name: VLLM_WORKER_MULTIPROC_METHOD
      value: spawn
    image: vllm/vllm-openai:v0.31.0
    name: kserve-container
    readinessProbe:
      failureThreshold: 3
      httpGet:
        path: /v1/models
        port: 8080
      periodSeconds: 10
      successThreshold: 1
      timeoutSeconds: 5
    resources:
      limits:
        cpu: "1"
        memory: 2Gi
      requests:
        cpu: "1"
        memory: 2Gi
    securityContext:
      allowPrivilegeEscalation: false
      capabilities:
        drop:
        - ALL
      privileged: false
    startupProbe:
      failureThreshold: 60
      httpGet:
        path: /v1/models
        port: 8080
      initialDelaySeconds: 30
      periodSeconds: 30
      successThreshold: 1
      timeoutSeconds: 10
    volumeMounts:
    - mountPath: /dev/shm
      name: devshm
  hostIPC: false
  supportedModelFormats:
  - autoSelect: true
    name: vLLM
    priority: 1
    version: "1"
  volumes:
  - emptyDir:
      medium: Memory
    name: devshm
---
apiVersion: serving.kserve.io/v1alpha1
kind: ClusterServingRuntime
metadata:
  annotations:
    serving.kserve.io/server-type: xgbserver
  name: kserve-xgbserver
spec:
  annotations:
    prometheus.kserve.io/path: /metrics
    prometheus.kserve.io/port: "8080"
  containers:
  - args:
    - --model_name={{.Name}}
    - --model_dir=/mnt/models
    - --http_port=8080
    - --nthread=1
    image: kserve/xgbserver:latest
    name: kserve-container
    resources:
      limits:
        cpu: "1"
        memory: 2Gi
      requests:
        cpu: "1"
        memory: 2Gi
    securityContext:
      allowPrivilegeEscalation: false
      capabilities:
        drop:
        - ALL
      privileged: false
      runAsNonRoot: true
  protocolVersions:
  - v1
  - v2
  supportedModelFormats:
  - autoSelect: true
    name: xgboost
    priority: 1
    version: "2"
KSERVE_RUNTIME_MANIFEST_EOF
}

get_kserve_llmisvcconfig_manifests() {
    cat <<'KSERVE_LLMISVCCONFIG_MANIFEST_EOF'
apiVersion: serving.kserve.io/v1alpha2
kind: LLMInferenceServiceConfig
metadata:
  annotations:
    internal.serving.kserve.io/kv-cache-shm-percent-of-cpu: "120"
  name: kserve-config-llm-decode-template
  namespace: kserve
spec:
  annotations:
    serving.kserve.io/enable-disaggregated-set: "true"
    serving.kserve.io/model-based-routing-enabled: "true"
  labels:
    serving.kserve.io/llmisvc-revision: placeholder
  template:
    containers:
    - image: ghcr.io/llm-d-incubation/kv-cache-evictor@sha256:3a3d2458d89fc40392b47b6e209c60932311c92933d8682505073dcd29b4e499
      imagePullPolicy: IfNotPresent
      name: pvc-evictor
      resources:
        limits:
          cpu: "4"
          memory: 2Gi
        requests:
          cpu: "1"
          memory: 1Gi
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop:
          - ALL
        runAsNonRoot: true
    - command:
      - /bin/bash
      - -c
      - |-
        if [ "$KSERVE_INFER_ROCE" = "true" ]; then
          echo "Trying to infer RoCE configs ... "
          grep -H . /sys/class/infiniband/*/ports/*/gids/* 2>/dev/null
          grep -H . /sys/class/infiniband/*/ports/*/gid_attrs/types/* 2>/dev/null

          cat /proc/driver/nvidia/params

          KSERVE_INFER_IB_GID_INDEX_GREP=${KSERVE_INFER_IB_GID_INDEX_GREP:-"RoCE v2"}

          echo "[Infer RoCE] Discovering active HCAs ..."
          active_hcas=()
          # Loop through all mlx5 devices found in sysfs
          for hca_dir in /sys/class/infiniband/mlx5_*; do
              # Ensure it's a directory before proceeding
              if [ -d "$hca_dir" ]; then
                  hca_name=$(basename "$hca_dir")
                  port_state_file="$hca_dir/ports/1/state" # Assume port 1
                  type_file="$hca_dir/ports/1/gid_attrs/types/*"

                  echo "[Infer RoCE] Check if the port state file ${port_state_file} exists and contains 'ACTIVE'"
                  if [ -f "$port_state_file" ] && grep -q "ACTIVE" "$port_state_file" && grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" ${type_file} 2>/dev/null; then
                      echo "[Infer RoCE] Found active HCA: $hca_name"
                      active_hcas+=("$hca_name")
                  else
                      echo "[Infer RoCE] Skipping inactive or down HCA: $hca_name"
                  fi
              fi
          done

          # Check if we found any active HCAs
          if [ ${#active_hcas[@]} -gt 0 ]; then
              # Join the array elements with a comma
              hca_port_pairs=()
              for hca in "${active_hcas[@]}"; do
                hca_port_pairs+=("${hca}:1")
              done

              active_hca_list=$(IFS=,; echo "${active_hcas[*]}")
              hca_port_pairs_list=$(IFS=,; echo "${hca_port_pairs[*]}")
              echo "[Infer RoCE] Setting active HCAs: ${active_hca_list}"
              export NCCL_IB_HCA=${NCCL_IB_HCA:-${active_hca_list}}
              export NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST:-${hca_port_pairs_list}}
              export UCX_NET_DEVICES=${UCX_NET_DEVICES:-${hca_port_pairs_list}}

              echo "[Infer RoCE] NCCL_IB_HCA=${NCCL_IB_HCA}"
              echo "[Infer RoCE] NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST}"
              echo "[Infer RoCE] UCX_NET_DEVICES=${UCX_NET_DEVICES}"
          else
              echo "[Infer RoCE] WARNING: No active RoCE HCAs found. NCCL_IB_HCA will not be set."
          fi

          if [ ${#active_hcas[@]} -gt 0 ]; then
              echo "[Infer RoCE] Finding GID_INDEX for each active HCA (SR-IOV compatible)..."

              # For SR-IOV environments, find the most common IPv4 RoCE v2 GID index across all HCAs
              declare -A gid_index_count
              declare -A hca_gid_index

              for hca_name in "${active_hcas[@]}"; do
                  echo "[Infer RoCE] Processing HCA: ${hca_name}"

                  # Find all RoCE v2 IPv4 GIDs for this HCA and count by index
                  for tpath in /sys/class/infiniband/${hca_name}/ports/1/gid_attrs/types/*; do
                      if grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" "$tpath" 2>/dev/null; then
                          idx=$(basename "$tpath")
                          gid_file="/sys/class/infiniband/${hca_name}/ports/1/gids/${idx}"
                          # Check for IPv4 GID (contains ffff:)
                          if [ -f "$gid_file" ] && grep -q "ffff:" "$gid_file"; then
                              gid_value=$(cat "$gid_file" 2>/dev/null || echo "")
                              echo "[Infer RoCE] Found IPv4 RoCE v2 GID for ${hca_name}: index=${idx}, gid=${gid_value}"
                              hca_gid_index["${hca_name}"]="${idx}"
                              gid_index_count["${idx}"]=$((${gid_index_count["${idx}"]} + 1))
                              break  # Use first found IPv4 GID per HCA
                          fi
                      fi
                  done
              done

              # Find the most common GID index (most likely to be consistent across nodes)
              best_gid_index=""
              max_count=0
              for idx in "${!gid_index_count[@]}"; do
                  count=${gid_index_count["${idx}"]}
                  echo "[Infer RoCE] GID_INDEX ${idx} found on ${count} HCAs"
                  if [ $count -gt $max_count ]; then
                      max_count=$count
                      best_gid_index="$idx"
                  fi
              done

              # Use deterministic fallback if tied - prefer index 3 (SR-IOV standard)
              if [ ${#gid_index_count[@]} -gt 1 ]; then
                  echo "[Infer RoCE] Multiple GID indices found, selecting most common: ${best_gid_index}"
                  # If there's a tie, prefer index 3 as it's most common in SR-IOV setups
                  if [ -n "${gid_index_count['3']}" ] && [ "${gid_index_count['3']}" -eq "$max_count" ]; then
                      best_gid_index="3"
                      echo "[Infer RoCE] Using deterministic fallback: GID_INDEX=3 (SR-IOV standard)"
                  fi
              fi

              # Check if GID_INDEX is already set via environment variables
              if [ -n "${NCCL_IB_GID_INDEX}" ]; then
                  echo "[Infer RoCE] Using pre-configured NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX} from environment"
                  export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                  export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                  echo "[Infer RoCE] Using pre-configured GID_INDEX=${NCCL_IB_GID_INDEX} for NCCL, NVSHMEM, and UCX"
              elif [ -n "$best_gid_index" ]; then
                  echo "[Infer RoCE] Selected GID_INDEX: ${best_gid_index} (found on ${max_count} HCAs)"

                  export NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX:-$best_gid_index}
                  export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$best_gid_index}
                  export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$best_gid_index}

                  echo "[Infer RoCE] Exported GID_INDEX=${best_gid_index} for NCCL, NVSHMEM, and UCX"
              else
                  echo "[Infer RoCE] ERROR: No valid IPv4 ${KSERVE_INFER_IB_GID_INDEX_GREP} GID_INDEX found on any HCA."
              fi
          else
              echo "[Infer RoCE] No active HCAs found, skipping GID_INDEX inference."
          fi
        fi

        # --disable-access-log-for-endpoints landed in vLLM 0.16.0 (vllm-project/vllm#30011).
        # Older versions still need the blanket --disable-uvicorn-access-log.
        ACCESS_LOG_ARGS="--disable-uvicorn-access-log"
        VLLM_VERSION=$(vllm --version 2>/dev/null | tail -1 | awk '{print $NF}')
        echo "[access-log-detect] vllm version='${VLLM_VERSION}'"
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.16.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.16.0" ]; then
          ACCESS_LOG_ARGS="--disable-access-log-for-endpoints /health,/metrics,/ping"
        fi
        echo "[access-log-detect] selected ACCESS_LOG_ARGS='${ACCESS_LOG_ARGS}'"

        {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}# Probe the flag itself because product images may report a product version.
        TLS_CIPHER_ARGS=""
        # --ssl-ciphers was added in vLLM 0.15.0; keep the probe for product builds with differing flags.
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.15.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.15.0" ]; then
          TLS_CIPHER_HELP="$(vllm serve --help=all 2>&1 || true)"
          case "${TLS_CIPHER_HELP}" in
            *--ssl-ciphers*) TLS_CIPHER_ARGS="--ssl-ciphers {{ .GlobalConfig.TLSCipherSuitesOpenSSL }}" ;;
            *) echo "[tls-profile] warning: this vLLM does not support --ssl-ciphers; continuing without the configured cipher policy" >&2 ;;
          esac
        else
          echo "[tls-profile] warning: vLLM ${VLLM_VERSION} is older than 0.15.0 and does not support --ssl-ciphers; continuing without the configured cipher policy" >&2
        fi
        {{ end }}

        # --shutdown-timeout landed in vLLM 0.18.0 (vllm-project/vllm#36666).
        SHUTDOWN_TIMEOUT_ARGS=""
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.18.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.18.0" ]; then
          SHUTDOWN_TIMEOUT_ARGS="--shutdown-timeout {{ shutdownTimeout .Spec.Template 15 }}"
        fi

        # A user-supplied --kv-transfer-config always wins; KServe only fills the flag when it is unset.
        KV_TRANSFER_ARGS=""
        if [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv-transfer-config"* ]] && [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv_transfer_config"* ]] && [[ "$*" != *"--kv-transfer-config"* ]] && [[ "$*" != *"--kv_transfer_config"* ]]; then
          # KSERVE_KV_TRANSFER_ARGS is set as a container env var by the config template;
          # it is empty (no-op) when KV cache offloading is not configured.
          if [ -n "${KSERVE_KV_TRANSFER_ARGS:-}" ]; then
            # --kv-transfer-config with OffloadingConnector requires vLLM 0.22.0+ (vllm-project/vllm#40020).
            if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.22.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.22.0" ]; then
              KV_TRANSFER_ARGS="${KSERVE_KV_TRANSFER_ARGS}"
            fi
          fi
          # This template is only composed for a disaggregated P/D topology (spec.prefill set).
          # Decode is the KV consumer; without a connector here it recomputes prefill's KV.
          # Only inject when NIXL is importable. CPU and other non-NIXL engine images
          # raise RuntimeError("NIXL is not available") and never finish starting.
          NIXL_PY=$(command -v python3 || command -v python || true)
          if [ -n "${NIXL_PY}" ] && "${NIXL_PY}" -c "import nixl" >/dev/null 2>&1; then
            if [ -n "${KV_TRANSFER_ARGS}" ]; then
              # Offloading is a tier, not a transport: keep the P/D transfer next to it.
              KV_TRANSFER_FLAG="--kv-transfer-config '"
              OFFLOADING_CONNECTOR="${KV_TRANSFER_ARGS#"${KV_TRANSFER_FLAG}"}"
              KV_TRANSFER_ARGS="${KV_TRANSFER_FLAG}{\"kv_connector\":\"MultiConnector\",\"kv_role\":\"kv_both\",\"kv_connector_extra_config\":{\"connectors\":[{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_consumer\"},${OFFLOADING_CONNECTOR%?}]}}'"
              echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_consumer) with the OffloadingConnector"
            else
              KV_TRANSFER_ARGS="--kv-transfer-config '{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_consumer\"}'"
              echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_consumer)"
            fi
          else
            echo "[kv-transfer] NIXL not available, P/D KV transfer stays disabled"
          fi
        fi


        # The vLLM Rust frontend, forced on with VLLM_USE_RUST_FRONTEND (parsed by
        # vLLM as bool(int(value)); any non-zero integer selects it), exits at startup
        # when it receives an argument on its unsupported list instead of ignoring it.
        # --root-path is redundant for these pods: the router's catch-all rule rewrites
        # the /<namespace>/<name> prefix away before requests reach the pod.
        # Python-frontend launches keep the full argument set.
        ROOT_PATH_ARGS="--root-path /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}"
        SSL_REFRESH_ARGS="--enable-ssl-refresh"
        RUST_FRONTEND_ENV="$(printf '%s' "${VLLM_USE_RUST_FRONTEND:-0}" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')"
        # Matched as a decimal integer, never evaluated: $(( )) reads 08 and 09 as
        # octal and fails the launch, while vLLM's int() parse is decimal.
        if [[ "$RUST_FRONTEND_ENV" =~ ^[+-]?[0-9]+$ ]] && [[ ! "$RUST_FRONTEND_ENV" =~ ^[+-]?0+$ ]]; then
          ROOT_PATH_ARGS=""
          echo "[rust-frontend] skipping --root-path: the router rewrites the path prefix before it reaches the pod" >&2
          # The Rust frontend reloads certificates since vLLM 0.36.0 (vllm-project/vllm#47362).
          if [[ ! "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] || [ "$(printf '%s\n%s\n' "0.36.0" "${VLLM_VERSION}" | sort -V | head -1)" != "0.36.0" ]; then
            SSL_REFRESH_ARGS=""
            echo "[rust-frontend] skipping --enable-ssl-refresh: the Rust frontend reloads certificates only since vLLM 0.36.0" >&2
          fi
          # The Rust frontend has no tracing (vllm-project/vllm#44757). The controller adds these
          # flags for spec.tracing when it cannot see the variable: envFrom, valueFrom, image ENV.
          KEPT_ARGS=()
          while [ $# -gt 0 ]; do
            case "$1" in
              --otlp[-_]traces[-_]endpoint*|--collect[-_]detailed[-_]traces*)
                echo "[rust-frontend] warning: skipping ${1%%=*}: the Rust frontend does not support tracing, so vLLM sends no traces" >&2
                while [ $# -gt 1 ] && [[ "$2" != -* ]]; do shift; done
                ;;
              *) KEPT_ARGS+=("$1") ;;
            esac
            shift
          done
          set -- "${KEPT_ARGS[@]}"
        fi

        eval "exec vllm serve ${KSERVE_MODEL_ARGS:-/mnt/models} \
          --served-model-name "{{ .Spec.Model.Name }}" "publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name }}" \
          --port 8001 \
          ${ROOT_PATH_ARGS} \
          ${ACCESS_LOG_ARGS} \
          ${SHUTDOWN_TIMEOUT_ARGS} \
          ${KV_TRANSFER_ARGS} \
          {{- if and .Spec.Parallelism .Spec.Parallelism.Tensor }} --tensor-parallel-size {{ .Spec.Parallelism.Tensor }}{{- end }} \
          {{ if .GlobalConfig.EnableTLS }}${SSL_REFRESH_ARGS}{{- end }} \
          {{ if .GlobalConfig.EnableTLS }}--ssl-certfile /var/run/kserve/tls/tls.crt{{- end }} \
          {{ if .GlobalConfig.EnableTLS }}--ssl-keyfile /var/run/kserve/tls/tls.key{{- end }} \
          {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}${TLS_CIPHER_ARGS}{{- end }} \
          ${VLLM_ADDITIONAL_ARGS} \
          \"\$@\""
      - --
      env:
      - name: KSERVE_ARGS_CONFIG_VERSION
        value: "1"
      - name: KSERVE_KV_TRANSFER_ARGS
        value: ""
      - name: KSERVE_MODEL_ARGS
        value: ""
      - name: HOME
        value: /home
      - name: VLLM_LOGGING_LEVEL
        value: INFO
      - name: HF_HUB_CACHE
        value: /models
      - name: VLLM_NIXL_SIDE_CHANNEL_HOST
        valueFrom:
          fieldRef:
            fieldPath: status.podIP
      image: vllm/vllm-openai:v0.34.0
      imagePullPolicy: IfNotPresent
      lifecycle:
        preStop:
          exec:
            command:
            - /bin/sleep
            - "15"
      livenessProbe:
        failureThreshold: 10
        httpGet:
          path: /health
          port: 8001
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        periodSeconds: 10
        timeoutSeconds: 1
      name: main
      ports:
      - containerPort: 8001
        protocol: TCP
      readinessProbe:
        failureThreshold: 2
        httpGet:
          path: /health
          port: 8001
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        periodSeconds: 1
        timeoutSeconds: 1
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop:
          - ALL
        readOnlyRootFilesystem: false
        runAsNonRoot: true
        runAsUser: 2000
        seccompProfile:
          type: RuntimeDefault
      startupProbe:
        failureThreshold: 60
        httpGet:
          path: /health
          port: 8001
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        periodSeconds: 10
      terminationMessagePath: /dev/termination-log
      terminationMessagePolicy: FallbackToLogsOnError
      volumeMounts:
      - mountPath: /home
        name: home
      - mountPath: /tmp
        name: tmp-dir
      - mountPath: /dev/shm
        name: dshm
      - mountPath: /models
        name: model-cache
      - mountPath: /var/run/kserve/tls
        name: tls-certs
        readOnly: true
    initContainers:
    - command:
      - /app/pd-sidecar
      - --port=8000
      - --model-server-port=8001
      - --kv-connector=nixlv2
      - --enable-ssrf-protection=true
      - --pool-group=inference.networking.k8s.io
      - --inference-pool={{ .GlobalConfig.InferencePoolNamespacedName }}
      - '{{ if .GlobalConfig.EnableTLS }}--secure-proxy=true{{else}}--secure-proxy=false{{-
        end }}'
      - '{{ if .GlobalConfig.EnableTLS }}--cert-path=/var/run/kserve/tls{{- end }}'
      - '{{ if .GlobalConfig.EnableTLS }}--enable-tls=decoder{{- end }}'
      - '{{ if .GlobalConfig.EnableTLS }}--enable-tls=prefiller{{- end }}'
      - '{{ if .GlobalConfig.TLSMinVersion }}--tls-min-version={{ .GlobalConfig.TLSMinVersion
        }}{{ else }}__KSERVE_OMIT_ARG__{{ end }}'
      - '{{ if .GlobalConfig.TLSCipherSuites }}--tls-cipher-suites={{ .GlobalConfig.TLSCipherSuites
        }}{{ else }}__KSERVE_OMIT_ARG__{{ end }}'
      env:
      - name: KSERVE_TRACING_CONFIG_VERSION
        value: "1"
      - name: INFERENCE_POOL_NAMESPACE
        valueFrom:
          fieldRef:
            fieldPath: metadata.namespace
      - name: SSL_CERT_DIR
        value: /var/run/kserve/tls:/var/run/secrets/kubernetes.io/serviceaccount:/etc/pki/tls/certs
      image: ghcr.io/llm-d/llm-d-router-disagg-sidecar:v1.1.0
      imagePullPolicy: IfNotPresent
      livenessProbe:
        failureThreshold: 3
        httpGet:
          path: /health
          port: 8000
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        initialDelaySeconds: 10
        periodSeconds: 10
        timeoutSeconds: 10
      name: llm-d-routing-sidecar
      ports:
      - containerPort: 8000
        protocol: TCP
      readinessProbe:
        failureThreshold: 10
        httpGet:
          path: /health
          port: 8000
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        initialDelaySeconds: 10
        periodSeconds: 10
        timeoutSeconds: 5
      resources: {}
      restartPolicy: Always
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop:
          - ALL
        readOnlyRootFilesystem: false
        runAsNonRoot: true
      terminationMessagePath: /dev/termination-log
      terminationMessagePolicy: FallbackToLogsOnError
      volumeMounts:
      - mountPath: /var/run/kserve/tls
        name: tls-certs
        readOnly: true
    terminationGracePeriodSeconds: 60
    volumes:
    - emptyDir: {}
      name: home
    - emptyDir: {}
      name: tmp-dir
    - emptyDir:
        medium: Memory
        sizeLimit: 1Gi
      name: dshm
    - emptyDir: {}
      name: model-cache
    - name: tls-certs
      secret:
        secretName: '{{ ChildName .ObjectMeta.Name `-kserve-self-signed-certs` }}'
---
apiVersion: serving.kserve.io/v1alpha2
kind: LLMInferenceServiceConfig
metadata:
  annotations:
    internal.serving.kserve.io/kv-cache-shm-percent-of-cpu: "120"
  name: kserve-config-llm-decode-worker-data-parallel
  namespace: kserve
spec:
  annotations:
    serving.kserve.io/enable-disaggregated-set: "true"
    serving.kserve.io/model-based-routing-enabled: "true"
  labels:
    serving.kserve.io/llmisvc-revision: placeholder
  template:
    containers:
    - image: ghcr.io/llm-d-incubation/kv-cache-evictor@sha256:3a3d2458d89fc40392b47b6e209c60932311c92933d8682505073dcd29b4e499
      imagePullPolicy: IfNotPresent
      name: pvc-evictor
      resources:
        limits:
          cpu: "4"
          memory: 2Gi
        requests:
          cpu: "1"
          memory: 1Gi
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop:
          - ALL
        runAsNonRoot: true
    - command:
      - /bin/bash
      - -c
      - |-
        # In some versions, ZMQ bind doesn't resolve the address through DNS
        # Retry DP_ADDRESS resolution (configurable attempts, default 30)
        RESOLVE_ATTEMPTS=${DP_ADDRESS_RESOLVE_ATTEMPTS:-30}
        for ((i=1; i<=RESOLVE_ATTEMPTS; i++)); do
          DP_ADDRESS=$(getent hosts ${LWS_LEADER_ADDRESS} | cut -d' ' -f1)
          if [ -n "$DP_ADDRESS" ]; then
            echo "DP_ADDRESS=${DP_ADDRESS} (resolved on attempt $i)"
            break
          else
            echo "DP_ADDRESS resolution failed on attempt $i, retrying..."
            sleep 1
          fi
        done

        if [ -z "$DP_ADDRESS" ]; then
          echo "WARNING: Failed to resolve DP_ADDRESS after ${RESOLVE_ATTEMPTS} attempts, falling back to LWS_LEADER_ADDRESS"
          DP_ADDRESS=${LWS_LEADER_ADDRESS}
          echo "DP_ADDRESS=${DP_ADDRESS} (fallback)"
        fi

        if [ "$KSERVE_INFER_ROCE" = "true" ]; then
          echo "Trying to infer RoCE configs ... "
          grep -H . /sys/class/infiniband/*/ports/*/gids/* 2>/dev/null
          grep -H . /sys/class/infiniband/*/ports/*/gid_attrs/types/* 2>/dev/null

          cat /proc/driver/nvidia/params

          KSERVE_INFER_IB_GID_INDEX_GREP=${KSERVE_INFER_IB_GID_INDEX_GREP:-"RoCE v2"}

          echo "[Infer RoCE] Discovering active HCAs ..."
          active_hcas=()
          # Loop through all mlx5 devices found in sysfs
          for hca_dir in /sys/class/infiniband/mlx5_*; do
              # Ensure it's a directory before proceeding
              if [ -d "$hca_dir" ]; then
                  hca_name=$(basename "$hca_dir")
                  port_state_file="$hca_dir/ports/1/state" # Assume port 1
                  type_file="$hca_dir/ports/1/gid_attrs/types/*"

                  echo "[Infer RoCE] Check if the port state file ${port_state_file} exists and contains 'ACTIVE'"
                  if [ -f "$port_state_file" ] && grep -q "ACTIVE" "$port_state_file" && grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" ${type_file} 2>/dev/null; then
                      echo "[Infer RoCE] Found active HCA: $hca_name"
                      active_hcas+=("$hca_name")
                  else
                      echo "[Infer RoCE] Skipping inactive or down HCA: $hca_name"
                  fi
              fi
          done

          # Check if we found any active HCAs
          if [ ${#active_hcas[@]} -gt 0 ]; then
              # Join the array elements with a comma
              hca_port_pairs=()
              for hca in "${active_hcas[@]}"; do
                hca_port_pairs+=("${hca}:1")
              done

              active_hca_list=$(IFS=,; echo "${active_hcas[*]}")
              hca_port_pairs_list=$(IFS=,; echo "${hca_port_pairs[*]}")
              echo "[Infer RoCE] Setting active HCAs: ${active_hca_list}"
              export NCCL_IB_HCA=${NCCL_IB_HCA:-${active_hca_list}}
              export NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST:-${hca_port_pairs_list}}
              export UCX_NET_DEVICES=${UCX_NET_DEVICES:-${hca_port_pairs_list}}

              echo "[Infer RoCE] NCCL_IB_HCA=${NCCL_IB_HCA}"
              echo "[Infer RoCE] NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST}"
              echo "[Infer RoCE] UCX_NET_DEVICES=${UCX_NET_DEVICES}"
          else
              echo "[Infer RoCE] WARNING: No active RoCE HCAs found. NCCL_IB_HCA will not be set."
          fi

          if [ ${#active_hcas[@]} -gt 0 ]; then
              echo "[Infer RoCE] Finding GID_INDEX for each active HCA (SR-IOV compatible)..."

              # For SR-IOV environments, find the most common IPv4 RoCE v2 GID index across all HCAs
              declare -A gid_index_count
              declare -A hca_gid_index

              for hca_name in "${active_hcas[@]}"; do
                  echo "[Infer RoCE] Processing HCA: ${hca_name}"

                  # Find all RoCE v2 IPv4 GIDs for this HCA and count by index
                  for tpath in /sys/class/infiniband/${hca_name}/ports/1/gid_attrs/types/*; do
                      if grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" "$tpath" 2>/dev/null; then
                          idx=$(basename "$tpath")
                          gid_file="/sys/class/infiniband/${hca_name}/ports/1/gids/${idx}"
                          # Check for IPv4 GID (contains ffff:)
                          if [ -f "$gid_file" ] && grep -q "ffff:" "$gid_file"; then
                              gid_value=$(cat "$gid_file" 2>/dev/null || echo "")
                              echo "[Infer RoCE] Found IPv4 RoCE v2 GID for ${hca_name}: index=${idx}, gid=${gid_value}"
                              hca_gid_index["${hca_name}"]="${idx}"
                              gid_index_count["${idx}"]=$((${gid_index_count["${idx}"]} + 1))
                              break  # Use first found IPv4 GID per HCA
                          fi
                      fi
                  done
              done

              # Find the most common GID index (most likely to be consistent across nodes)
              best_gid_index=""
              max_count=0
              for idx in "${!gid_index_count[@]}"; do
                  count=${gid_index_count["${idx}"]}
                  echo "[Infer RoCE] GID_INDEX ${idx} found on ${count} HCAs"
                  if [ $count -gt $max_count ]; then
                      max_count=$count
                      best_gid_index="$idx"
                  fi
              done

              # Use deterministic fallback if tied - prefer index 3 (SR-IOV standard)
              if [ ${#gid_index_count[@]} -gt 1 ]; then
                  echo "[Infer RoCE] Multiple GID indices found, selecting most common: ${best_gid_index}"
                  # If there's a tie, prefer index 3 as it's most common in SR-IOV setups
                  if [ -n "${gid_index_count['3']}" ] && [ "${gid_index_count['3']}" -eq "$max_count" ]; then
                      best_gid_index="3"
                      echo "[Infer RoCE] Using deterministic fallback: GID_INDEX=3 (SR-IOV standard)"
                  fi
              fi

              # Check if GID_INDEX is already set via environment variables
              if [ -n "${NCCL_IB_GID_INDEX}" ]; then
                  echo "[Infer RoCE] Using pre-configured NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX} from environment"
                  export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                  export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                  echo "[Infer RoCE] Using pre-configured GID_INDEX=${NCCL_IB_GID_INDEX} for NCCL, NVSHMEM, and UCX"
              elif [ -n "$best_gid_index" ]; then
                  echo "[Infer RoCE] Selected GID_INDEX: ${best_gid_index} (found on ${max_count} HCAs)"

                  export NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX:-$best_gid_index}
                  export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$best_gid_index}
                  export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$best_gid_index}

                  echo "[Infer RoCE] Exported GID_INDEX=${best_gid_index} for NCCL, NVSHMEM, and UCX"
              else
                  echo "[Infer RoCE] ERROR: No valid IPv4 ${KSERVE_INFER_IB_GID_INDEX_GREP} GID_INDEX found on any HCA."
              fi
          else
              echo "[Infer RoCE] No active HCAs found, skipping GID_INDEX inference."
          fi
        fi

        START_RANK=0

        # --disable-access-log-for-endpoints landed in vLLM 0.16.0 (vllm-project/vllm#30011).
        # Older versions still need the blanket --disable-uvicorn-access-log.
        ACCESS_LOG_ARGS="--disable-uvicorn-access-log"
        VLLM_VERSION=$(vllm --version 2>/dev/null | tail -1 | awk '{print $NF}')
        echo "[access-log-detect] vllm version='${VLLM_VERSION}'"
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.16.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.16.0" ]; then
          ACCESS_LOG_ARGS="--disable-access-log-for-endpoints /health,/metrics,/ping"
        fi
        echo "[access-log-detect] selected ACCESS_LOG_ARGS='${ACCESS_LOG_ARGS}'"

        # --shutdown-timeout landed in vLLM 0.18.0 (vllm-project/vllm#36666).
        SHUTDOWN_TIMEOUT_ARGS=""
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.18.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.18.0" ]; then
          SHUTDOWN_TIMEOUT_ARGS="--shutdown-timeout {{ shutdownTimeout .Spec.Template 15 }}"
        fi

        # A user-supplied --kv-transfer-config always wins; KServe only fills the flag when it is unset.
        KV_TRANSFER_ARGS=""
        if [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv-transfer-config"* ]] && [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv_transfer_config"* ]] && [[ "$*" != *"--kv-transfer-config"* ]] && [[ "$*" != *"--kv_transfer_config"* ]]; then
          # KSERVE_KV_TRANSFER_ARGS is set as a container env var by the config template;
          # it is empty (no-op) when KV cache offloading is not configured.
          if [ -n "${KSERVE_KV_TRANSFER_ARGS:-}" ]; then
            # --kv-transfer-config with OffloadingConnector requires vLLM 0.22.0+ (vllm-project/vllm#40020).
            if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.22.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.22.0" ]; then
              KV_TRANSFER_ARGS="${KSERVE_KV_TRANSFER_ARGS}"
            fi
          fi
          # This template is only composed for a disaggregated P/D topology (spec.prefill set).
          # Decode is the KV consumer; without a connector here it recomputes prefill's KV.
          # Only inject when NIXL is importable. CPU and other non-NIXL engine images
          # raise RuntimeError("NIXL is not available") and never finish starting.
          NIXL_PY=$(command -v python3 || command -v python || true)
          if [ -n "${NIXL_PY}" ] && "${NIXL_PY}" -c "import nixl" >/dev/null 2>&1; then
            if [ -n "${KV_TRANSFER_ARGS}" ]; then
              # Offloading is a tier, not a transport: keep the P/D transfer next to it.
              KV_TRANSFER_FLAG="--kv-transfer-config '"
              OFFLOADING_CONNECTOR="${KV_TRANSFER_ARGS#"${KV_TRANSFER_FLAG}"}"
              KV_TRANSFER_ARGS="${KV_TRANSFER_FLAG}{\"kv_connector\":\"MultiConnector\",\"kv_role\":\"kv_both\",\"kv_connector_extra_config\":{\"connectors\":[{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_consumer\"},${OFFLOADING_CONNECTOR%?}]}}'"
              echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_consumer) with the OffloadingConnector"
            else
              KV_TRANSFER_ARGS="--kv-transfer-config '{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_consumer\"}'"
              echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_consumer)"
            fi
          else
            echo "[kv-transfer] NIXL not available, P/D KV transfer stays disabled"
          fi
        fi


        # The vLLM Rust frontend, forced on with VLLM_USE_RUST_FRONTEND (parsed by
        # vLLM as bool(int(value)); any non-zero integer selects it), exits at startup
        # when it receives an argument on its unsupported list instead of ignoring it.
        # --root-path is redundant for these pods: the router's catch-all rule rewrites
        # the /<namespace>/<name> prefix away before requests reach the pod.
        # Python-frontend launches keep the full argument set.
        ROOT_PATH_ARGS="--root-path /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}"
        SSL_REFRESH_ARGS="--enable-ssl-refresh"
        RUST_FRONTEND_ENV="$(printf '%s' "${VLLM_USE_RUST_FRONTEND:-0}" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')"
        # Matched as a decimal integer, never evaluated: $(( )) reads 08 and 09 as
        # octal and fails the launch, while vLLM's int() parse is decimal.
        if [[ "$RUST_FRONTEND_ENV" =~ ^[+-]?[0-9]+$ ]] && [[ ! "$RUST_FRONTEND_ENV" =~ ^[+-]?0+$ ]]; then
          ROOT_PATH_ARGS=""
          echo "[rust-frontend] skipping --root-path: the router rewrites the path prefix before it reaches the pod" >&2
          # The Rust frontend reloads certificates since vLLM 0.36.0 (vllm-project/vllm#47362).
          if [[ ! "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] || [ "$(printf '%s\n%s\n' "0.36.0" "${VLLM_VERSION}" | sort -V | head -1)" != "0.36.0" ]; then
            SSL_REFRESH_ARGS=""
            echo "[rust-frontend] skipping --enable-ssl-refresh: the Rust frontend reloads certificates only since vLLM 0.36.0" >&2
          fi
          # The Rust frontend has no tracing (vllm-project/vllm#44757). The controller adds these
          # flags for spec.tracing when it cannot see the variable: envFrom, valueFrom, image ENV.
          KEPT_ARGS=()
          while [ $# -gt 0 ]; do
            case "$1" in
              --otlp[-_]traces[-_]endpoint*|--collect[-_]detailed[-_]traces*)
                echo "[rust-frontend] warning: skipping ${1%%=*}: the Rust frontend does not support tracing, so vLLM sends no traces" >&2
                while [ $# -gt 1 ] && [[ "$2" != -* ]]; do shift; done
                ;;
              *) KEPT_ARGS+=("$1") ;;
            esac
            shift
          done
          set -- "${KEPT_ARGS[@]}"
        fi

        {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}TLS_CIPHER_ARGS=""
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.15.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.15.0" ]; then
          TLS_CIPHER_HELP="$(vllm serve --help=all 2>&1 || true)"
          case "${TLS_CIPHER_HELP}" in
            *--ssl-ciphers*) TLS_CIPHER_ARGS="--ssl-ciphers {{ .GlobalConfig.TLSCipherSuitesOpenSSL }}" ;;
            *) echo "[tls-profile] warning: this vLLM does not support --ssl-ciphers; continuing without the configured cipher policy" >&2 ;;
          esac
        else
          echo "[tls-profile] warning: vLLM ${VLLM_VERSION} is older than 0.15.0 and does not support --ssl-ciphers; continuing without the configured cipher policy" >&2
        fi
        {{ end }}eval "exec vllm serve \
          ${KSERVE_MODEL_ARGS:-/mnt/models} \
          --served-model-name "{{ .Spec.Model.Name }}" "publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name }}" \
          --port 8001 \
          ${ROOT_PATH_ARGS} \
          --api-server-count ${VLLM_API_SERVER_COUNT:-8} \
          {{- if and .Spec.Parallelism .Spec.Parallelism.Expert -}}--enable-expert-parallel{{- end }} \
          {{- if and .Spec.Parallelism .Spec.Parallelism.Tensor -}}--tensor-parallel-size {{ .Spec.Parallelism.Tensor }}{{- end }} \
          --data-parallel-size {{ or (and .Spec.Parallelism .Spec.Parallelism.Data) 1 }} \
          --data-parallel-size-local {{ or (and .Spec.Parallelism .Spec.Parallelism.DataLocal) 1 }} \
          --data-parallel-address ${DP_ADDRESS} \
          --data-parallel-rpc-port {{ if and .Spec.Parallelism .Spec.Parallelism.DataRPCPort }}{{ .Spec.Parallelism.DataRPCPort }}{{ else }}5555{{- end }} \
          --data-parallel-start-rank $START_RANK \
          ${ACCESS_LOG_ARGS} \
          ${SHUTDOWN_TIMEOUT_ARGS} \
          ${KV_TRANSFER_ARGS} \
          {{ if .GlobalConfig.EnableTLS }}${SSL_REFRESH_ARGS}{{- end }} \
          {{ if .GlobalConfig.EnableTLS }}--ssl-certfile /var/run/kserve/tls/tls.crt{{- end }} \
          {{ if .GlobalConfig.EnableTLS }}--ssl-keyfile /var/run/kserve/tls/tls.key{{- end }} \
          {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}${TLS_CIPHER_ARGS}{{- end }} \
          ${VLLM_ADDITIONAL_ARGS} \
          \"\$@\""
      - --
      env:
      - name: KSERVE_ARGS_CONFIG_VERSION
        value: "1"
      - name: KSERVE_KV_TRANSFER_ARGS
        value: ""
      - name: KSERVE_MODEL_ARGS
        value: ""
      - name: HOME
        value: /home
      - name: VLLM_LOGGING_LEVEL
        value: INFO
      - name: HF_HUB_CACHE
        value: /models
      - name: VLLM_NIXL_SIDE_CHANNEL_HOST
        valueFrom:
          fieldRef:
            fieldPath: status.podIP
      image: vllm/vllm-openai:v0.34.0
      imagePullPolicy: IfNotPresent
      lifecycle:
        preStop:
          exec:
            command:
            - /bin/sleep
            - "15"
      livenessProbe:
        failureThreshold: 10
        httpGet:
          path: /health
          port: 8001
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        periodSeconds: 10
        timeoutSeconds: 1
      name: main
      ports:
      - containerPort: 8001
        protocol: TCP
      readinessProbe:
        failureThreshold: 2
        httpGet:
          path: /health
          port: 8001
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        periodSeconds: 1
        timeoutSeconds: 1
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          add:
          - IPC_LOCK
          - SYS_RAWIO
          - NET_RAW
          drop:
          - ALL
        readOnlyRootFilesystem: false
        runAsNonRoot: true
        runAsUser: 2000
        seccompProfile:
          type: RuntimeDefault
      startupProbe:
        failureThreshold: 60
        httpGet:
          path: /health
          port: 8001
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        periodSeconds: 10
      terminationMessagePath: /dev/termination-log
      terminationMessagePolicy: FallbackToLogsOnError
      volumeMounts:
      - mountPath: /home
        name: home
      - mountPath: /tmp
        name: tmp-dir
      - mountPath: /dev/shm
        name: dshm
      - mountPath: /models
        name: model-cache
      - mountPath: /var/run/kserve/tls
        name: tls-certs
        readOnly: true
    initContainers:
    - command:
      - /app/pd-sidecar
      - --port=8000
      - --model-server-port=8001
      - --kv-connector=nixlv2
      - --enable-ssrf-protection=true
      - --pool-group=inference.networking.k8s.io
      - --inference-pool={{ .GlobalConfig.InferencePoolNamespacedName }}
      - '{{ if .GlobalConfig.EnableTLS }}--secure-proxy=true{{else}}--secure-proxy=false{{-
        end }}'
      - '{{ if .GlobalConfig.EnableTLS }}--cert-path=/var/run/kserve/tls{{- end }}'
      - '{{ if .GlobalConfig.EnableTLS }}--enable-tls=decoder{{- end }}'
      - '{{ if .GlobalConfig.EnableTLS }}--enable-tls=prefiller{{- end }}'
      - '{{ if .GlobalConfig.TLSMinVersion }}--tls-min-version={{ .GlobalConfig.TLSMinVersion
        }}{{ else }}__KSERVE_OMIT_ARG__{{ end }}'
      - '{{ if .GlobalConfig.TLSCipherSuites }}--tls-cipher-suites={{ .GlobalConfig.TLSCipherSuites
        }}{{ else }}__KSERVE_OMIT_ARG__{{ end }}'
      env:
      - name: KSERVE_TRACING_CONFIG_VERSION
        value: "1"
      - name: INFERENCE_POOL_NAMESPACE
        valueFrom:
          fieldRef:
            fieldPath: metadata.namespace
      - name: SSL_CERT_DIR
        value: /var/run/kserve/tls:/var/run/secrets/kubernetes.io/serviceaccount:/etc/pki/tls/certs
      image: ghcr.io/llm-d/llm-d-router-disagg-sidecar:v1.1.0
      imagePullPolicy: IfNotPresent
      livenessProbe:
        failureThreshold: 3
        httpGet:
          path: /health
          port: 8000
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        initialDelaySeconds: 10
        periodSeconds: 10
        timeoutSeconds: 10
      name: llm-d-routing-sidecar
      ports:
      - containerPort: 8000
        protocol: TCP
      readinessProbe:
        failureThreshold: 10
        httpGet:
          path: /health
          port: 8000
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        initialDelaySeconds: 10
        periodSeconds: 10
        timeoutSeconds: 5
      restartPolicy: Always
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop:
          - ALL
        readOnlyRootFilesystem: false
        runAsNonRoot: true
        seccompProfile:
          type: RuntimeDefault
      terminationMessagePath: /dev/termination-log
      terminationMessagePolicy: FallbackToLogsOnError
      volumeMounts:
      - mountPath: /var/run/kserve/tls
        name: tls-certs
        readOnly: true
    terminationGracePeriodSeconds: 60
    volumes:
    - emptyDir: {}
      name: home
    - emptyDir: {}
      name: tmp-dir
    - emptyDir:
        medium: Memory
        sizeLimit: 8Gi
      name: dshm
    - emptyDir: {}
      name: model-cache
    - name: tls-certs
      secret:
        secretName: '{{ ChildName .ObjectMeta.Name `-kserve-self-signed-certs` }}'
  worker:
    containers:
    - command:
      - /bin/bash
      - -c
      - |-
        # In some versions, ZMQ bind doesn't resolve the address through DNS
        # Retry DP_ADDRESS resolution (configurable attempts, default 30)
        RESOLVE_ATTEMPTS=${DP_ADDRESS_RESOLVE_ATTEMPTS:-30}
        for ((i=1; i<=RESOLVE_ATTEMPTS; i++)); do
          DP_ADDRESS=$(getent hosts ${LWS_LEADER_ADDRESS} | cut -d' ' -f1)
          if [ -n "$DP_ADDRESS" ]; then
            echo "DP_ADDRESS=${DP_ADDRESS} (resolved on attempt $i)"
            break
          else
            echo "DP_ADDRESS resolution failed on attempt $i, retrying..."
            sleep 1
          fi
        done

        if [ -z "$DP_ADDRESS" ]; then
          echo "WARNING: Failed to resolve DP_ADDRESS after ${RESOLVE_ATTEMPTS} attempts, falling back to LWS_LEADER_ADDRESS"
          DP_ADDRESS=${LWS_LEADER_ADDRESS}
          echo "DP_ADDRESS=${DP_ADDRESS} (fallback)"
        fi

        if [ "$KSERVE_INFER_ROCE" = "true" ]; then
          echo "Trying to infer RoCE configs ... "
          grep -H . /sys/class/infiniband/*/ports/*/gids/* 2>/dev/null
          grep -H . /sys/class/infiniband/*/ports/*/gid_attrs/types/* 2>/dev/null

          cat /proc/driver/nvidia/params

          KSERVE_INFER_IB_GID_INDEX_GREP=${KSERVE_INFER_IB_GID_INDEX_GREP:-"RoCE v2"}

          echo "[Infer RoCE] Discovering active HCAs ..."
          active_hcas=()
          # Loop through all mlx5 devices found in sysfs
          for hca_dir in /sys/class/infiniband/mlx5_*; do
              # Ensure it's a directory before proceeding
              if [ -d "$hca_dir" ]; then
                  hca_name=$(basename "$hca_dir")
                  port_state_file="$hca_dir/ports/1/state" # Assume port 1
                  type_file="$hca_dir/ports/1/gid_attrs/types/*"

                  echo "[Infer RoCE] Check if the port state file ${port_state_file} exists and contains 'ACTIVE'"
                  if [ -f "$port_state_file" ] && grep -q "ACTIVE" "$port_state_file" && grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" ${type_file} 2>/dev/null; then
                      echo "[Infer RoCE] Found active HCA: $hca_name"
                      active_hcas+=("$hca_name")
                  else
                      echo "[Infer RoCE] Skipping inactive or down HCA: $hca_name"
                  fi
              fi
          done

          # Check if we found any active HCAs
          if [ ${#active_hcas[@]} -gt 0 ]; then
              # Join the array elements with a comma
              hca_port_pairs=()
              for hca in "${active_hcas[@]}"; do
                hca_port_pairs+=("${hca}:1")
              done

              active_hca_list=$(IFS=,; echo "${active_hcas[*]}")
              hca_port_pairs_list=$(IFS=,; echo "${hca_port_pairs[*]}")
              echo "[Infer RoCE] Setting active HCAs: ${active_hca_list}"
              export NCCL_IB_HCA=${NCCL_IB_HCA:-${active_hca_list}}
              export NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST:-${hca_port_pairs_list}}
              export UCX_NET_DEVICES=${UCX_NET_DEVICES:-${hca_port_pairs_list}}

              echo "[Infer RoCE] NCCL_IB_HCA=${NCCL_IB_HCA}"
              echo "[Infer RoCE] NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST}"
              echo "[Infer RoCE] UCX_NET_DEVICES=${UCX_NET_DEVICES}"
          else
              echo "[Infer RoCE] WARNING: No active RoCE HCAs found. NCCL_IB_HCA will not be set."
          fi

          if [ ${#active_hcas[@]} -gt 0 ]; then
              echo "[Infer RoCE] Finding GID_INDEX for each active HCA (SR-IOV compatible)..."

              # For SR-IOV environments, find the most common IPv4 RoCE v2 GID index across all HCAs
              declare -A gid_index_count
              declare -A hca_gid_index

              for hca_name in "${active_hcas[@]}"; do
                  echo "[Infer RoCE] Processing HCA: ${hca_name}"

                  # Find all RoCE v2 IPv4 GIDs for this HCA and count by index
                  for tpath in /sys/class/infiniband/${hca_name}/ports/1/gid_attrs/types/*; do
                      if grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" "$tpath" 2>/dev/null; then
                          idx=$(basename "$tpath")
                          gid_file="/sys/class/infiniband/${hca_name}/ports/1/gids/${idx}"
                          # Check for IPv4 GID (contains ffff:)
                          if [ -f "$gid_file" ] && grep -q "ffff:" "$gid_file"; then
                              gid_value=$(cat "$gid_file" 2>/dev/null || echo "")
                              echo "[Infer RoCE] Found IPv4 RoCE v2 GID for ${hca_name}: index=${idx}, gid=${gid_value}"
                              hca_gid_index["${hca_name}"]="${idx}"
                              gid_index_count["${idx}"]=$((${gid_index_count["${idx}"]} + 1))
                              break  # Use first found IPv4 GID per HCA
                          fi
                      fi
                  done
              done

              # Find the most common GID index (most likely to be consistent across nodes)
              best_gid_index=""
              max_count=0
              for idx in "${!gid_index_count[@]}"; do
                  count=${gid_index_count["${idx}"]}
                  echo "[Infer RoCE] GID_INDEX ${idx} found on ${count} HCAs"
                  if [ $count -gt $max_count ]; then
                      max_count=$count
                      best_gid_index="$idx"
                  fi
              done

              # Use deterministic fallback if tied - prefer index 3 (SR-IOV standard)
              if [ ${#gid_index_count[@]} -gt 1 ]; then
                  echo "[Infer RoCE] Multiple GID indices found, selecting most common: ${best_gid_index}"
                  # If there's a tie, prefer index 3 as it's most common in SR-IOV setups
                  if [ -n "${gid_index_count['3']}" ] && [ "${gid_index_count['3']}" -eq "$max_count" ]; then
                      best_gid_index="3"
                      echo "[Infer RoCE] Using deterministic fallback: GID_INDEX=3 (SR-IOV standard)"
                  fi
              fi

              # Check if GID_INDEX is already set via environment variables
              if [ -n "${NCCL_IB_GID_INDEX}" ]; then
                  echo "[Infer RoCE] Using pre-configured NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX} from environment"
                  export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                  export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                  echo "[Infer RoCE] Using pre-configured GID_INDEX=${NCCL_IB_GID_INDEX} for NCCL, NVSHMEM, and UCX"
              elif [ -n "$best_gid_index" ]; then
                  echo "[Infer RoCE] Selected GID_INDEX: ${best_gid_index} (found on ${max_count} HCAs)"

                  export NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX:-$best_gid_index}
                  export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$best_gid_index}
                  export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$best_gid_index}

                  echo "[Infer RoCE] Exported GID_INDEX=${best_gid_index} for NCCL, NVSHMEM, and UCX"
              else
                  echo "[Infer RoCE] ERROR: No valid IPv4 ${KSERVE_INFER_IB_GID_INDEX_GREP} GID_INDEX found on any HCA."
              fi
          else
              echo "[Infer RoCE] No active HCAs found, skipping GID_INDEX inference."
          fi
        fi

        START_RANK=$(( ${LWS_WORKER_INDEX:-0} * {{ or (and .Spec.Parallelism .Spec.Parallelism.DataLocal) 1 }} ))

        # --disable-access-log-for-endpoints landed in vLLM 0.16.0 (vllm-project/vllm#30011).
        # Older versions still need the blanket --disable-uvicorn-access-log.
        ACCESS_LOG_ARGS="--disable-uvicorn-access-log"
        VLLM_VERSION=$(vllm --version 2>/dev/null | tail -1 | awk '{print $NF}')
        echo "[access-log-detect] vllm version='${VLLM_VERSION}'"
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.16.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.16.0" ]; then
          ACCESS_LOG_ARGS="--disable-access-log-for-endpoints /health,/metrics,/ping"
        fi
        echo "[access-log-detect] selected ACCESS_LOG_ARGS='${ACCESS_LOG_ARGS}'"

        # --shutdown-timeout landed in vLLM 0.18.0 (vllm-project/vllm#36666).
        SHUTDOWN_TIMEOUT_ARGS=""
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.18.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.18.0" ]; then
          SHUTDOWN_TIMEOUT_ARGS="--shutdown-timeout {{ shutdownTimeout .Spec.Worker 15 }}"
        fi

        # A user-supplied --kv-transfer-config always wins; KServe only fills the flag when it is unset.
        KV_TRANSFER_ARGS=""
        if [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv-transfer-config"* ]] && [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv_transfer_config"* ]] && [[ "$*" != *"--kv-transfer-config"* ]] && [[ "$*" != *"--kv_transfer_config"* ]]; then
          # KSERVE_KV_TRANSFER_ARGS is set as a container env var by the config template;
          # it is empty (no-op) when KV cache offloading is not configured.
          if [ -n "${KSERVE_KV_TRANSFER_ARGS:-}" ]; then
            # --kv-transfer-config with OffloadingConnector requires vLLM 0.22.0+ (vllm-project/vllm#40020).
            if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.22.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.22.0" ]; then
              KV_TRANSFER_ARGS="${KSERVE_KV_TRANSFER_ARGS}"
            fi
          fi
          # This template is only composed for a disaggregated P/D topology (spec.prefill set).
          # Decode is the KV consumer; without a connector here it recomputes prefill's KV.
          # Only inject when NIXL is importable. CPU and other non-NIXL engine images
          # raise RuntimeError("NIXL is not available") and never finish starting.
          NIXL_PY=$(command -v python3 || command -v python || true)
          if [ -n "${NIXL_PY}" ] && "${NIXL_PY}" -c "import nixl" >/dev/null 2>&1; then
            if [ -n "${KV_TRANSFER_ARGS}" ]; then
              # Offloading is a tier, not a transport: keep the P/D transfer next to it.
              KV_TRANSFER_FLAG="--kv-transfer-config '"
              OFFLOADING_CONNECTOR="${KV_TRANSFER_ARGS#"${KV_TRANSFER_FLAG}"}"
              KV_TRANSFER_ARGS="${KV_TRANSFER_FLAG}{\"kv_connector\":\"MultiConnector\",\"kv_role\":\"kv_both\",\"kv_connector_extra_config\":{\"connectors\":[{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_consumer\"},${OFFLOADING_CONNECTOR%?}]}}'"
              echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_consumer) with the OffloadingConnector"
            else
              KV_TRANSFER_ARGS="--kv-transfer-config '{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_consumer\"}'"
              echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_consumer)"
            fi
          else
            echo "[kv-transfer] NIXL not available, P/D KV transfer stays disabled"
          fi
        fi


        # The vLLM Rust frontend, forced on with VLLM_USE_RUST_FRONTEND (parsed by
        # vLLM as bool(int(value)); any non-zero integer selects it), exits at startup
        # when it receives an argument on its unsupported list instead of ignoring it.
        # --root-path is redundant for these pods: the router's catch-all rule rewrites
        # the /<namespace>/<name> prefix away before requests reach the pod.
        # Python-frontend launches keep the full argument set.
        ROOT_PATH_ARGS="--root-path /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}"
        SSL_REFRESH_ARGS="--enable-ssl-refresh"
        RUST_FRONTEND_ENV="$(printf '%s' "${VLLM_USE_RUST_FRONTEND:-0}" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')"
        # Matched as a decimal integer, never evaluated: $(( )) reads 08 and 09 as
        # octal and fails the launch, while vLLM's int() parse is decimal.
        if [[ "$RUST_FRONTEND_ENV" =~ ^[+-]?[0-9]+$ ]] && [[ ! "$RUST_FRONTEND_ENV" =~ ^[+-]?0+$ ]]; then
          ROOT_PATH_ARGS=""
          echo "[rust-frontend] skipping --root-path: the router rewrites the path prefix before it reaches the pod" >&2
          # The Rust frontend reloads certificates since vLLM 0.36.0 (vllm-project/vllm#47362).
          if [[ ! "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] || [ "$(printf '%s\n%s\n' "0.36.0" "${VLLM_VERSION}" | sort -V | head -1)" != "0.36.0" ]; then
            SSL_REFRESH_ARGS=""
            echo "[rust-frontend] skipping --enable-ssl-refresh: the Rust frontend reloads certificates only since vLLM 0.36.0" >&2
          fi
          # The Rust frontend has no tracing (vllm-project/vllm#44757). The controller adds these
          # flags for spec.tracing when it cannot see the variable: envFrom, valueFrom, image ENV.
          KEPT_ARGS=()
          while [ $# -gt 0 ]; do
            case "$1" in
              --otlp[-_]traces[-_]endpoint*|--collect[-_]detailed[-_]traces*)
                echo "[rust-frontend] warning: skipping ${1%%=*}: the Rust frontend does not support tracing, so vLLM sends no traces" >&2
                while [ $# -gt 1 ] && [[ "$2" != -* ]]; do shift; done
                ;;
              *) KEPT_ARGS+=("$1") ;;
            esac
            shift
          done
          set -- "${KEPT_ARGS[@]}"
        fi

        {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}TLS_CIPHER_ARGS=""
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.15.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.15.0" ]; then
          TLS_CIPHER_HELP="$(vllm serve --help=all 2>&1 || true)"
          case "${TLS_CIPHER_HELP}" in
            *--ssl-ciphers*) TLS_CIPHER_ARGS="--ssl-ciphers {{ .GlobalConfig.TLSCipherSuitesOpenSSL }}" ;;
            *) echo "[tls-profile] warning: this vLLM does not support --ssl-ciphers; continuing without the configured cipher policy" >&2 ;;
          esac
        else
          echo "[tls-profile] warning: vLLM ${VLLM_VERSION} is older than 0.15.0 and does not support --ssl-ciphers; continuing without the configured cipher policy" >&2
        fi
        {{ end }}eval "exec vllm serve \
          ${KSERVE_MODEL_ARGS:-/mnt/models} \
          --served-model-name "{{ .Spec.Model.Name }}" "publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name }}" \
          --port 8001 \
          ${ROOT_PATH_ARGS} \
          {{- if and .Spec.Parallelism .Spec.Parallelism.Expert }}--enable-expert-parallel{{- end }} \
          {{- if and .Spec.Parallelism .Spec.Parallelism.Tensor }}--tensor-parallel-size {{ .Spec.Parallelism.Tensor }}{{- end }} \
          --data-parallel-size {{ or (and .Spec.Parallelism .Spec.Parallelism.Data) 1 }} \
          --data-parallel-size-local {{ or (and .Spec.Parallelism .Spec.Parallelism.DataLocal) 1 }} \
          --data-parallel-address ${DP_ADDRESS} \
          --data-parallel-rpc-port {{ if and .Spec.Parallelism .Spec.Parallelism.DataRPCPort }}{{ .Spec.Parallelism.DataRPCPort }}{{ else }}5555{{- end }} \
          --data-parallel-start-rank $START_RANK \
          --headless \
          ${ACCESS_LOG_ARGS} \
          ${SHUTDOWN_TIMEOUT_ARGS} \
          ${KV_TRANSFER_ARGS} \
          {{ if .GlobalConfig.EnableTLS }}${SSL_REFRESH_ARGS}{{- end }} \
          {{ if .GlobalConfig.EnableTLS }}--ssl-certfile /var/run/kserve/tls/tls.crt{{- end }} \
          {{ if .GlobalConfig.EnableTLS }}--ssl-keyfile /var/run/kserve/tls/tls.key{{- end }} \
          {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}${TLS_CIPHER_ARGS}{{- end }} \
          ${VLLM_ADDITIONAL_ARGS} \
          \"\$@\""
      - --
      env:
      - name: KSERVE_ARGS_CONFIG_VERSION
        value: "1"
      - name: KSERVE_KV_TRANSFER_ARGS
        value: ""
      - name: KSERVE_MODEL_ARGS
        value: ""
      - name: HOME
        value: /home
      - name: VLLM_LOGGING_LEVEL
        value: INFO
      - name: HF_HUB_CACHE
        value: /models
      - name: VLLM_NIXL_SIDE_CHANNEL_HOST
        valueFrom:
          fieldRef:
            fieldPath: status.podIP
      - name: VLLM_RANDOMIZE_DP_DUMMY_INPUTS
        value: "1"
      image: vllm/vllm-openai:v0.34.0
      imagePullPolicy: IfNotPresent
      lifecycle:
        preStop:
          exec:
            command:
            - /bin/sleep
            - "15"
      name: main
      ports:
      - containerPort: 8001
        protocol: TCP
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          add:
          - IPC_LOCK
          - SYS_RAWIO
          - NET_RAW
          drop:
          - ALL
        readOnlyRootFilesystem: false
        runAsNonRoot: true
        runAsUser: 2000
        seccompProfile:
          type: RuntimeDefault
      terminationMessagePath: /dev/termination-log
      terminationMessagePolicy: FallbackToLogsOnError
      volumeMounts:
      - mountPath: /home
        name: home
      - mountPath: /tmp
        name: tmp-dir
      - mountPath: /dev/shm
        name: dshm
      - mountPath: /models
        name: model-cache
      - mountPath: /var/run/kserve/tls
        name: tls-certs
        readOnly: true
    terminationGracePeriodSeconds: 60
    volumes:
    - emptyDir: {}
      name: home
    - emptyDir: {}
      name: tmp-dir
    - emptyDir:
        medium: Memory
        sizeLimit: 8Gi
      name: dshm
    - emptyDir: {}
      name: model-cache
    - name: tls-certs
      secret:
        secretName: '{{ ChildName .ObjectMeta.Name `-kserve-self-signed-certs` }}'
---
apiVersion: serving.kserve.io/v1alpha2
kind: LLMInferenceServiceConfig
metadata:
  annotations:
    internal.serving.kserve.io/kv-cache-shm-percent-of-cpu: "120"
    serving.kserve.io/replaces-preset: config-llm-decode-worker-data-parallel
  name: kserve-config-llm-decode-worker-data-parallel-multi-port
  namespace: kserve
spec:
  annotations:
    llm-d.ai/active-ports: '{{ activeDataParallelPortsV1 .Spec.Parallelism }}'
    serving.kserve.io/enable-disaggregated-set: "true"
    serving.kserve.io/model-based-routing-enabled: "true"
  labels:
    kserve.io/component: workload
    serving.kserve.io/llmisvc-revision: placeholder
  template:
    containers:
    - image: ghcr.io/llm-d-incubation/kv-cache-evictor@sha256:3a3d2458d89fc40392b47b6e209c60932311c92933d8682505073dcd29b4e499
      imagePullPolicy: IfNotPresent
      name: pvc-evictor
      resources:
        limits:
          cpu: "4"
          memory: 2Gi
        requests:
          cpu: "1"
          memory: 1Gi
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop:
          - ALL
        runAsNonRoot: true
    - command:
      - /bin/bash
      - -c
      - |-
        # In some versions, ZMQ bind doesn't resolve the address through DNS
        # Retry DP_ADDRESS resolution (configurable attempts, default 30)
        RESOLVE_ATTEMPTS=${DP_ADDRESS_RESOLVE_ATTEMPTS:-30}
        for ((i=1; i<=RESOLVE_ATTEMPTS; i++)); do
          DP_ADDRESS=$(getent hosts ${LWS_LEADER_ADDRESS} | cut -d' ' -f1)
          if [ -n "$DP_ADDRESS" ]; then
            echo "DP_ADDRESS=${DP_ADDRESS} (resolved on attempt $i)"
            break
          else
            echo "DP_ADDRESS resolution failed on attempt $i, retrying..."
            sleep 1
          fi
        done

        if [ -z "$DP_ADDRESS" ]; then
          echo "WARNING: Failed to resolve DP_ADDRESS after ${RESOLVE_ATTEMPTS} attempts, falling back to LWS_LEADER_ADDRESS"
          DP_ADDRESS=${LWS_LEADER_ADDRESS}
          echo "DP_ADDRESS=${DP_ADDRESS} (fallback)"
        fi

        if [ "$KSERVE_INFER_ROCE" = "true" ]; then
          echo "Trying to infer RoCE configs ... "
          grep -H . /sys/class/infiniband/*/ports/*/gids/* 2>/dev/null
          grep -H . /sys/class/infiniband/*/ports/*/gid_attrs/types/* 2>/dev/null

          cat /proc/driver/nvidia/params

          KSERVE_INFER_IB_GID_INDEX_GREP=${KSERVE_INFER_IB_GID_INDEX_GREP:-"RoCE v2"}

          echo "[Infer RoCE] Discovering active HCAs ..."
          active_hcas=()
          # Loop through all mlx5 devices found in sysfs
          for hca_dir in /sys/class/infiniband/mlx5_*; do
              # Ensure it's a directory before proceeding
              if [ -d "$hca_dir" ]; then
                  hca_name=$(basename "$hca_dir")
                  port_state_file="$hca_dir/ports/1/state" # Assume port 1
                  type_file="$hca_dir/ports/1/gid_attrs/types/*"

                  echo "[Infer RoCE] Check if the port state file ${port_state_file} exists and contains 'ACTIVE'"
                  if [ -f "$port_state_file" ] && grep -q "ACTIVE" "$port_state_file" && grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" ${type_file} 2>/dev/null; then
                      echo "[Infer RoCE] Found active HCA: $hca_name"
                      active_hcas+=("$hca_name")
                  else
                      echo "[Infer RoCE] Skipping inactive or down HCA: $hca_name"
                  fi
              fi
          done

          # Check if we found any active HCAs
          if [ ${#active_hcas[@]} -gt 0 ]; then
              # Join the array elements with a comma
              hca_port_pairs=()
              for hca in "${active_hcas[@]}"; do
                hca_port_pairs+=("${hca}:1")
              done

              active_hca_list=$(IFS=,; echo "${active_hcas[*]}")
              hca_port_pairs_list=$(IFS=,; echo "${hca_port_pairs[*]}")
              echo "[Infer RoCE] Setting active HCAs: ${active_hca_list}"
              export NCCL_IB_HCA=${NCCL_IB_HCA:-${active_hca_list}}
              export NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST:-${hca_port_pairs_list}}
              export UCX_NET_DEVICES=${UCX_NET_DEVICES:-${hca_port_pairs_list}}

              echo "[Infer RoCE] NCCL_IB_HCA=${NCCL_IB_HCA}"
              echo "[Infer RoCE] NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST}"
              echo "[Infer RoCE] UCX_NET_DEVICES=${UCX_NET_DEVICES}"
          else
              echo "[Infer RoCE] WARNING: No active RoCE HCAs found. NCCL_IB_HCA will not be set."
          fi

          if [ ${#active_hcas[@]} -gt 0 ]; then
              echo "[Infer RoCE] Finding GID_INDEX for each active HCA (SR-IOV compatible)..."

              # For SR-IOV environments, find the most common IPv4 RoCE v2 GID index across all HCAs
              declare -A gid_index_count
              declare -A hca_gid_index

              for hca_name in "${active_hcas[@]}"; do
                  echo "[Infer RoCE] Processing HCA: ${hca_name}"

                  # Find all RoCE v2 IPv4 GIDs for this HCA and count by index
                  for tpath in /sys/class/infiniband/${hca_name}/ports/1/gid_attrs/types/*; do
                      if grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" "$tpath" 2>/dev/null; then
                          idx=$(basename "$tpath")
                          gid_file="/sys/class/infiniband/${hca_name}/ports/1/gids/${idx}"
                          # Check for IPv4 GID (contains ffff:)
                          if [ -f "$gid_file" ] && grep -q "ffff:" "$gid_file"; then
                              gid_value=$(cat "$gid_file" 2>/dev/null || echo "")
                              echo "[Infer RoCE] Found IPv4 RoCE v2 GID for ${hca_name}: index=${idx}, gid=${gid_value}"
                              hca_gid_index["${hca_name}"]="${idx}"
                              gid_index_count["${idx}"]=$((${gid_index_count["${idx}"]} + 1))
                              break  # Use first found IPv4 GID per HCA
                          fi
                      fi
                  done
              done

              # Find the most common GID index (most likely to be consistent across nodes)
              best_gid_index=""
              max_count=0
              for idx in "${!gid_index_count[@]}"; do
                  count=${gid_index_count["${idx}"]}
                  echo "[Infer RoCE] GID_INDEX ${idx} found on ${count} HCAs"
                  if [ $count -gt $max_count ]; then
                      max_count=$count
                      best_gid_index="$idx"
                  fi
              done

              # Use deterministic fallback if tied - prefer index 3 (SR-IOV standard)
              if [ ${#gid_index_count[@]} -gt 1 ]; then
                  echo "[Infer RoCE] Multiple GID indices found, selecting most common: ${best_gid_index}"
                  # If there's a tie, prefer index 3 as it's most common in SR-IOV setups
                  if [ -n "${gid_index_count['3']}" ] && [ "${gid_index_count['3']}" -eq "$max_count" ]; then
                      best_gid_index="3"
                      echo "[Infer RoCE] Using deterministic fallback: GID_INDEX=3 (SR-IOV standard)"
                  fi
              fi

              # Check if GID_INDEX is already set via environment variables
              if [ -n "${NCCL_IB_GID_INDEX}" ]; then
                  echo "[Infer RoCE] Using pre-configured NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX} from environment"
                  export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                  export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                  echo "[Infer RoCE] Using pre-configured GID_INDEX=${NCCL_IB_GID_INDEX} for NCCL, NVSHMEM, and UCX"
              elif [ -n "$best_gid_index" ]; then
                  echo "[Infer RoCE] Selected GID_INDEX: ${best_gid_index} (found on ${max_count} HCAs)"

                  export NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX:-$best_gid_index}
                  export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$best_gid_index}
                  export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$best_gid_index}

                  echo "[Infer RoCE] Exported GID_INDEX=${best_gid_index} for NCCL, NVSHMEM, and UCX"
              else
                  echo "[Infer RoCE] ERROR: No valid IPv4 ${KSERVE_INFER_IB_GID_INDEX_GREP} GID_INDEX found on any HCA."
              fi
          else
              echo "[Infer RoCE] No active HCAs found, skipping GID_INDEX inference."
          fi
        fi

        START_RANK=0

        # --disable-access-log-for-endpoints landed in vLLM 0.16.0 (vllm-project/vllm#30011).
        # Older versions still need the blanket --disable-uvicorn-access-log.
        ACCESS_LOG_ARGS="--disable-uvicorn-access-log"
        VLLM_VERSION=$(vllm --version 2>/dev/null | tail -1 | awk '{print $NF}')
        echo "[access-log-detect] vllm version='${VLLM_VERSION}'"
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.16.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.16.0" ]; then
          ACCESS_LOG_ARGS="--disable-access-log-for-endpoints /health,/metrics,/ping"
        fi
        echo "[access-log-detect] selected ACCESS_LOG_ARGS='${ACCESS_LOG_ARGS}'"

        # --shutdown-timeout landed in vLLM 0.18.0 (vllm-project/vllm#36666).
        SHUTDOWN_TIMEOUT_ARGS=""
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.18.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.18.0" ]; then
          SHUTDOWN_TIMEOUT_ARGS="--shutdown-timeout {{ shutdownTimeout .Spec.Template 15 }}"
        fi

        # A user-supplied --kv-transfer-config always wins; KServe only fills the flag when it is unset.
        KV_TRANSFER_ARGS=""
        if [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv-transfer-config"* ]] && [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv_transfer_config"* ]] && [[ "$*" != *"--kv-transfer-config"* ]] && [[ "$*" != *"--kv_transfer_config"* ]]; then
          # KSERVE_KV_TRANSFER_ARGS is set as a container env var by the config template;
          # it is empty (no-op) when KV cache offloading is not configured.
          if [ -n "${KSERVE_KV_TRANSFER_ARGS:-}" ]; then
            # --kv-transfer-config with OffloadingConnector requires vLLM 0.22.0+ (vllm-project/vllm#40020).
            if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.22.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.22.0" ]; then
              KV_TRANSFER_ARGS="${KSERVE_KV_TRANSFER_ARGS}"
            fi
          fi
          # This template is only composed for a disaggregated P/D topology (spec.prefill set).
          # Decode is the KV consumer; without a connector here it recomputes prefill's KV.
          # Only inject when NIXL is importable. CPU and other non-NIXL engine images
          # raise RuntimeError("NIXL is not available") and never finish starting.
          NIXL_PY=$(command -v python3 || command -v python || true)
          if [ -n "${NIXL_PY}" ] && "${NIXL_PY}" -c "import nixl" >/dev/null 2>&1; then
            if [ -n "${KV_TRANSFER_ARGS}" ]; then
              # Offloading is a tier, not a transport: keep the P/D transfer next to it.
              KV_TRANSFER_FLAG="--kv-transfer-config '"
              OFFLOADING_CONNECTOR="${KV_TRANSFER_ARGS#"${KV_TRANSFER_FLAG}"}"
              KV_TRANSFER_ARGS="${KV_TRANSFER_FLAG}{\"kv_connector\":\"MultiConnector\",\"kv_role\":\"kv_both\",\"kv_connector_extra_config\":{\"connectors\":[{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_consumer\"},${OFFLOADING_CONNECTOR%?}]}}'"
              echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_consumer) with the OffloadingConnector"
            else
              KV_TRANSFER_ARGS="--kv-transfer-config '{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_consumer\"}'"
              echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_consumer)"
            fi
          else
            echo "[kv-transfer] NIXL not available, P/D KV transfer stays disabled"
          fi
        fi


        # The vLLM Rust frontend, forced on with VLLM_USE_RUST_FRONTEND (parsed by
        # vLLM as bool(int(value)); any non-zero integer selects it), exits at startup
        # when it receives an argument on its unsupported list instead of ignoring it.
        # --root-path is redundant for these pods: the router's catch-all rule rewrites
        # the /<namespace>/<name> prefix away before requests reach the pod.
        # Python-frontend launches keep the full argument set.
        ROOT_PATH_ARGS="--root-path /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}"
        SSL_REFRESH_ARGS="--enable-ssl-refresh"
        RUST_FRONTEND_ENV="$(printf '%s' "${VLLM_USE_RUST_FRONTEND:-0}" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')"
        # Matched as a decimal integer, never evaluated: $(( )) reads 08 and 09 as
        # octal and fails the launch, while vLLM's int() parse is decimal.
        if [[ "$RUST_FRONTEND_ENV" =~ ^[+-]?[0-9]+$ ]] && [[ ! "$RUST_FRONTEND_ENV" =~ ^[+-]?0+$ ]]; then
          ROOT_PATH_ARGS=""
          echo "[rust-frontend] skipping --root-path: the router rewrites the path prefix before it reaches the pod" >&2
          # The Rust frontend reloads certificates since vLLM 0.36.0 (vllm-project/vllm#47362).
          if [[ ! "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] || [ "$(printf '%s\n%s\n' "0.36.0" "${VLLM_VERSION}" | sort -V | head -1)" != "0.36.0" ]; then
            SSL_REFRESH_ARGS=""
            echo "[rust-frontend] skipping --enable-ssl-refresh: the Rust frontend reloads certificates only since vLLM 0.36.0" >&2
          fi
          # The Rust frontend has no tracing (vllm-project/vllm#44757). The controller adds these
          # flags for spec.tracing when it cannot see the variable: envFrom, valueFrom, image ENV.
          KEPT_ARGS=()
          while [ $# -gt 0 ]; do
            case "$1" in
              --otlp[-_]traces[-_]endpoint*|--collect[-_]detailed[-_]traces*)
                echo "[rust-frontend] warning: skipping ${1%%=*}: the Rust frontend does not support tracing, so vLLM sends no traces" >&2
                while [ $# -gt 1 ] && [[ "$2" != -* ]]; do shift; done
                ;;
              *) KEPT_ARGS+=("$1") ;;
            esac
            shift
          done
          set -- "${KEPT_ARGS[@]}"
        fi

        eval "exec vllm serve \
          ${KSERVE_MODEL_ARGS:-/mnt/models} \
          --served-model-name "{{ .Spec.Model.Name }}" "publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name }}" \
          --port 8200 \
          ${ROOT_PATH_ARGS} \
          {{- if and .Spec.Parallelism .Spec.Parallelism.Expert -}}--enable-expert-parallel{{- end }} \
          {{- if and .Spec.Parallelism .Spec.Parallelism.Tensor -}}--tensor-parallel-size {{ .Spec.Parallelism.Tensor }}{{- end }} \
          --data-parallel-size {{ or (and .Spec.Parallelism .Spec.Parallelism.Data) 1 }} \
          --data-parallel-size-local {{ or (and .Spec.Parallelism .Spec.Parallelism.DataLocal) 1 }} \
          --data-parallel-address ${DP_ADDRESS} \
          --data-parallel-rpc-port {{ if and .Spec.Parallelism .Spec.Parallelism.DataRPCPort }}{{ .Spec.Parallelism.DataRPCPort }}{{ else }}5555{{- end }} \
          {{ if gt (localDataParallelRanksV1 (and .Spec.Parallelism)) 1 }}--data-parallel-multi-port-external-lb --data-parallel-supervisor-port=8208 --data-parallel-start-rank $START_RANK{{ else }}--data-parallel-rank $START_RANK{{ end }} \
          ${ACCESS_LOG_ARGS} \
          ${SHUTDOWN_TIMEOUT_ARGS} \
          ${KV_TRANSFER_ARGS} \
          {{ if .GlobalConfig.EnableTLS }}${SSL_REFRESH_ARGS}{{- end }} \
          {{ if .GlobalConfig.EnableTLS }}--ssl-certfile /var/run/kserve/tls/tls.crt{{- end }} \
          {{ if .GlobalConfig.EnableTLS }}--ssl-keyfile /var/run/kserve/tls/tls.key{{- end }} \
          ${VLLM_ADDITIONAL_ARGS} \
          \"\$@\""
      - --
      env:
      - name: KSERVE_ARGS_CONFIG_VERSION
        value: "1"
      - name: KSERVE_KV_TRANSFER_ARGS
        value: ""
      - name: KSERVE_MODEL_ARGS
        value: ""
      - name: HOME
        value: /home
      - name: VLLM_LOGGING_LEVEL
        value: INFO
      - name: HF_HUB_CACHE
        value: /models
      - name: VLLM_NIXL_SIDE_CHANNEL_HOST
        valueFrom:
          fieldRef:
            fieldPath: status.podIP
      - name: VLLM_ENGINE_READY_TIMEOUT_S
        value: "3000"
      - name: VLLM_RANDOMIZE_DP_DUMMY_INPUTS
        value: "1"
      - name: VLLM_SKIP_P2P_CHECK
        value: "1"
      - name: NVIDIA_GDRCOPY
        value: enabled
      - name: GLOO_SOCKET_IFNAME
        value: eth0
      - name: NCCL_SOCKET_IFNAME
        value: eth0
      - name: CUDA_CACHE_PATH
        value: /var/cache/vllm/cuda
      - name: CCACHE_DIR
        value: /var/cache/vllm/ccache
      - name: VLLM_CACHE_ROOT
        value: /var/cache/vllm/vllm
      - name: FLASHINFER_WORKSPACE_BASE
        value: /var/cache/vllm/flashinfer
      image: vllm/vllm-openai:v0.34.0
      imagePullPolicy: IfNotPresent
      lifecycle:
        preStop:
          exec:
            command:
            - /bin/sleep
            - "15"
      livenessProbe:
        failureThreshold: 10
        httpGet:
          path: /health
          port: '{{ if gt (localDataParallelRanksV1 (and .Spec.Parallelism)) 1 }}dp-supervisor{{
            else }}dp-rank-0{{ end }}'
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        periodSeconds: 10
        timeoutSeconds: 1
      name: main
      ports:
      - containerPort: 8208
        name: dp-supervisor
        protocol: TCP
      - containerPort: 8200
        name: dp-rank-0
        protocol: TCP
      - containerPort: 8201
        name: dp-rank-1
        protocol: TCP
      - containerPort: 8202
        name: dp-rank-2
        protocol: TCP
      - containerPort: 8203
        name: dp-rank-3
        protocol: TCP
      - containerPort: 8204
        name: dp-rank-4
        protocol: TCP
      - containerPort: 8205
        name: dp-rank-5
        protocol: TCP
      - containerPort: 8206
        name: dp-rank-6
        protocol: TCP
      - containerPort: 8207
        name: dp-rank-7
        protocol: TCP
      readinessProbe:
        failureThreshold: 2
        httpGet:
          path: '{{ if gt (localDataParallelRanksV1 (and .Spec.Parallelism)) 1 }}/readyz{{
            else }}/health{{ end }}'
          port: '{{ if gt (localDataParallelRanksV1 (and .Spec.Parallelism)) 1 }}dp-supervisor{{
            else }}dp-rank-0{{ end }}'
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        periodSeconds: 1
        timeoutSeconds: 1
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          add:
          - IPC_LOCK
          - SYS_RAWIO
          - NET_RAW
          drop:
          - ALL
        readOnlyRootFilesystem: false
        runAsNonRoot: true
        runAsUser: 2000
        seccompProfile:
          type: RuntimeDefault
      startupProbe:
        failureThreshold: 60
        httpGet:
          path: /health
          port: '{{ if gt (localDataParallelRanksV1 (and .Spec.Parallelism)) 1 }}dp-supervisor{{
            else }}dp-rank-0{{ end }}'
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        periodSeconds: 10
      terminationMessagePath: /dev/termination-log
      terminationMessagePolicy: FallbackToLogsOnError
      volumeMounts:
      - mountPath: /home
        name: home
      - mountPath: /tmp
        name: tmp-dir
      - mountPath: /var/cache/vllm
        name: jit-cache
      - mountPath: /dev/shm
        name: dshm
      - mountPath: /models
        name: model-cache
      - mountPath: /var/run/kserve/tls
        name: tls-certs
        readOnly: true
    initContainers:
    - command:
      - /app/pd-sidecar
      - --port=8000
      - --model-server-port=8200
      - --data-parallel-size={{ or (and .Spec.Parallelism .Spec.Parallelism.DataLocal)
        1 }}
      - --kv-connector=nixlv2
      - --enable-ssrf-protection=true
      - --pool-group=inference.networking.k8s.io
      - --inference-pool={{ .GlobalConfig.InferencePoolNamespacedName }}
      - '{{ if .GlobalConfig.EnableTLS }}--secure-proxy=true{{else}}--secure-proxy=false{{-
        end }}'
      - '{{ if .GlobalConfig.EnableTLS }}--cert-path=/var/run/kserve/tls{{- end }}'
      - '{{ if .GlobalConfig.EnableTLS }}--enable-tls=decoder{{- end }}'
      - '{{ if .GlobalConfig.EnableTLS }}--enable-tls=prefiller{{- end }}'
      env:
      - name: KSERVE_TRACING_CONFIG_VERSION
        value: "1"
      - name: INFERENCE_POOL_NAMESPACE
        valueFrom:
          fieldRef:
            fieldPath: metadata.namespace
      - name: POD_IP
        valueFrom:
          fieldRef:
            fieldPath: status.podIP
      - name: SSL_CERT_DIR
        value: /var/run/kserve/tls:/var/run/secrets/kubernetes.io/serviceaccount:/etc/pki/tls/certs
      image: ghcr.io/llm-d/llm-d-router-disagg-sidecar:v1.1.0
      imagePullPolicy: IfNotPresent
      livenessProbe:
        failureThreshold: 3
        httpGet:
          path: /health
          port: routing-sidecar
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        initialDelaySeconds: 10
        periodSeconds: 10
        timeoutSeconds: 10
      name: llm-d-routing-sidecar
      ports:
      - containerPort: 8000
        name: routing-sidecar
        protocol: TCP
      - containerPort: 8001
        name: dp-proxy-1
        protocol: TCP
      - containerPort: 8002
        name: dp-proxy-2
        protocol: TCP
      - containerPort: 8003
        name: dp-proxy-3
        protocol: TCP
      - containerPort: 8004
        name: dp-proxy-4
        protocol: TCP
      - containerPort: 8005
        name: dp-proxy-5
        protocol: TCP
      - containerPort: 8006
        name: dp-proxy-6
        protocol: TCP
      - containerPort: 8007
        name: dp-proxy-7
        protocol: TCP
      readinessProbe:
        failureThreshold: 10
        httpGet:
          path: /health
          port: routing-sidecar
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        initialDelaySeconds: 10
        periodSeconds: 10
        timeoutSeconds: 5
      restartPolicy: Always
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop:
          - ALL
        readOnlyRootFilesystem: false
        runAsNonRoot: true
        seccompProfile:
          type: RuntimeDefault
      terminationMessagePath: /dev/termination-log
      terminationMessagePolicy: FallbackToLogsOnError
      volumeMounts:
      - mountPath: /var/run/kserve/tls
        name: tls-certs
        readOnly: true
    terminationGracePeriodSeconds: 60
    volumes:
    - emptyDir: {}
      name: home
    - emptyDir: {}
      name: tmp-dir
    - emptyDir: {}
      name: jit-cache
    - emptyDir:
        medium: Memory
        sizeLimit: 8Gi
      name: dshm
    - emptyDir: {}
      name: model-cache
    - name: tls-certs
      secret:
        secretName: '{{ ChildName .ObjectMeta.Name `-kserve-self-signed-certs` }}'
  worker:
    containers:
    - command:
      - /bin/bash
      - -c
      - |-
        # In some versions, ZMQ bind doesn't resolve the address through DNS
        # Retry DP_ADDRESS resolution (configurable attempts, default 30)
        RESOLVE_ATTEMPTS=${DP_ADDRESS_RESOLVE_ATTEMPTS:-30}
        for ((i=1; i<=RESOLVE_ATTEMPTS; i++)); do
          DP_ADDRESS=$(getent hosts ${LWS_LEADER_ADDRESS} | cut -d' ' -f1)
          if [ -n "$DP_ADDRESS" ]; then
            echo "DP_ADDRESS=${DP_ADDRESS} (resolved on attempt $i)"
            break
          else
            echo "DP_ADDRESS resolution failed on attempt $i, retrying..."
            sleep 1
          fi
        done

        if [ -z "$DP_ADDRESS" ]; then
          echo "WARNING: Failed to resolve DP_ADDRESS after ${RESOLVE_ATTEMPTS} attempts, falling back to LWS_LEADER_ADDRESS"
          DP_ADDRESS=${LWS_LEADER_ADDRESS}
          echo "DP_ADDRESS=${DP_ADDRESS} (fallback)"
        fi

        if [ "$KSERVE_INFER_ROCE" = "true" ]; then
          echo "Trying to infer RoCE configs ... "
          grep -H . /sys/class/infiniband/*/ports/*/gids/* 2>/dev/null
          grep -H . /sys/class/infiniband/*/ports/*/gid_attrs/types/* 2>/dev/null

          cat /proc/driver/nvidia/params

          KSERVE_INFER_IB_GID_INDEX_GREP=${KSERVE_INFER_IB_GID_INDEX_GREP:-"RoCE v2"}

          echo "[Infer RoCE] Discovering active HCAs ..."
          active_hcas=()
          # Loop through all mlx5 devices found in sysfs
          for hca_dir in /sys/class/infiniband/mlx5_*; do
              # Ensure it's a directory before proceeding
              if [ -d "$hca_dir" ]; then
                  hca_name=$(basename "$hca_dir")
                  port_state_file="$hca_dir/ports/1/state" # Assume port 1
                  type_file="$hca_dir/ports/1/gid_attrs/types/*"

                  echo "[Infer RoCE] Check if the port state file ${port_state_file} exists and contains 'ACTIVE'"
                  if [ -f "$port_state_file" ] && grep -q "ACTIVE" "$port_state_file" && grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" ${type_file} 2>/dev/null; then
                      echo "[Infer RoCE] Found active HCA: $hca_name"
                      active_hcas+=("$hca_name")
                  else
                      echo "[Infer RoCE] Skipping inactive or down HCA: $hca_name"
                  fi
              fi
          done

          # Check if we found any active HCAs
          if [ ${#active_hcas[@]} -gt 0 ]; then
              # Join the array elements with a comma
              hca_port_pairs=()
              for hca in "${active_hcas[@]}"; do
                hca_port_pairs+=("${hca}:1")
              done

              active_hca_list=$(IFS=,; echo "${active_hcas[*]}")
              hca_port_pairs_list=$(IFS=,; echo "${hca_port_pairs[*]}")
              echo "[Infer RoCE] Setting active HCAs: ${active_hca_list}"
              export NCCL_IB_HCA=${NCCL_IB_HCA:-${active_hca_list}}
              export NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST:-${hca_port_pairs_list}}
              export UCX_NET_DEVICES=${UCX_NET_DEVICES:-${hca_port_pairs_list}}

              echo "[Infer RoCE] NCCL_IB_HCA=${NCCL_IB_HCA}"
              echo "[Infer RoCE] NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST}"
              echo "[Infer RoCE] UCX_NET_DEVICES=${UCX_NET_DEVICES}"
          else
              echo "[Infer RoCE] WARNING: No active RoCE HCAs found. NCCL_IB_HCA will not be set."
          fi

          if [ ${#active_hcas[@]} -gt 0 ]; then
              echo "[Infer RoCE] Finding GID_INDEX for each active HCA (SR-IOV compatible)..."

              # For SR-IOV environments, find the most common IPv4 RoCE v2 GID index across all HCAs
              declare -A gid_index_count
              declare -A hca_gid_index

              for hca_name in "${active_hcas[@]}"; do
                  echo "[Infer RoCE] Processing HCA: ${hca_name}"

                  # Find all RoCE v2 IPv4 GIDs for this HCA and count by index
                  for tpath in /sys/class/infiniband/${hca_name}/ports/1/gid_attrs/types/*; do
                      if grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" "$tpath" 2>/dev/null; then
                          idx=$(basename "$tpath")
                          gid_file="/sys/class/infiniband/${hca_name}/ports/1/gids/${idx}"
                          # Check for IPv4 GID (contains ffff:)
                          if [ -f "$gid_file" ] && grep -q "ffff:" "$gid_file"; then
                              gid_value=$(cat "$gid_file" 2>/dev/null || echo "")
                              echo "[Infer RoCE] Found IPv4 RoCE v2 GID for ${hca_name}: index=${idx}, gid=${gid_value}"
                              hca_gid_index["${hca_name}"]="${idx}"
                              gid_index_count["${idx}"]=$((${gid_index_count["${idx}"]} + 1))
                              break  # Use first found IPv4 GID per HCA
                          fi
                      fi
                  done
              done

              # Find the most common GID index (most likely to be consistent across nodes)
              best_gid_index=""
              max_count=0
              for idx in "${!gid_index_count[@]}"; do
                  count=${gid_index_count["${idx}"]}
                  echo "[Infer RoCE] GID_INDEX ${idx} found on ${count} HCAs"
                  if [ $count -gt $max_count ]; then
                      max_count=$count
                      best_gid_index="$idx"
                  fi
              done

              # Use deterministic fallback if tied - prefer index 3 (SR-IOV standard)
              if [ ${#gid_index_count[@]} -gt 1 ]; then
                  echo "[Infer RoCE] Multiple GID indices found, selecting most common: ${best_gid_index}"
                  # If there's a tie, prefer index 3 as it's most common in SR-IOV setups
                  if [ -n "${gid_index_count['3']}" ] && [ "${gid_index_count['3']}" -eq "$max_count" ]; then
                      best_gid_index="3"
                      echo "[Infer RoCE] Using deterministic fallback: GID_INDEX=3 (SR-IOV standard)"
                  fi
              fi

              # Check if GID_INDEX is already set via environment variables
              if [ -n "${NCCL_IB_GID_INDEX}" ]; then
                  echo "[Infer RoCE] Using pre-configured NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX} from environment"
                  export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                  export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                  echo "[Infer RoCE] Using pre-configured GID_INDEX=${NCCL_IB_GID_INDEX} for NCCL, NVSHMEM, and UCX"
              elif [ -n "$best_gid_index" ]; then
                  echo "[Infer RoCE] Selected GID_INDEX: ${best_gid_index} (found on ${max_count} HCAs)"

                  export NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX:-$best_gid_index}
                  export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$best_gid_index}
                  export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$best_gid_index}

                  echo "[Infer RoCE] Exported GID_INDEX=${best_gid_index} for NCCL, NVSHMEM, and UCX"
              else
                  echo "[Infer RoCE] ERROR: No valid IPv4 ${KSERVE_INFER_IB_GID_INDEX_GREP} GID_INDEX found on any HCA."
              fi
          else
              echo "[Infer RoCE] No active HCAs found, skipping GID_INDEX inference."
          fi
        fi

        START_RANK=$(( ${LWS_WORKER_INDEX:-0} * {{ or (and .Spec.Parallelism .Spec.Parallelism.DataLocal) 1 }} ))

        # --disable-access-log-for-endpoints landed in vLLM 0.16.0 (vllm-project/vllm#30011).
        # Older versions still need the blanket --disable-uvicorn-access-log.
        ACCESS_LOG_ARGS="--disable-uvicorn-access-log"
        VLLM_VERSION=$(vllm --version 2>/dev/null | tail -1 | awk '{print $NF}')
        echo "[access-log-detect] vllm version='${VLLM_VERSION}'"
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.16.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.16.0" ]; then
          ACCESS_LOG_ARGS="--disable-access-log-for-endpoints /health,/metrics,/ping"
        fi
        echo "[access-log-detect] selected ACCESS_LOG_ARGS='${ACCESS_LOG_ARGS}'"

        # --shutdown-timeout landed in vLLM 0.18.0 (vllm-project/vllm#36666).
        SHUTDOWN_TIMEOUT_ARGS=""
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.18.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.18.0" ]; then
          SHUTDOWN_TIMEOUT_ARGS="--shutdown-timeout {{ shutdownTimeout .Spec.Worker 15 }}"
        fi

        # A user-supplied --kv-transfer-config always wins; KServe only fills the flag when it is unset.
        KV_TRANSFER_ARGS=""
        if [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv-transfer-config"* ]] && [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv_transfer_config"* ]] && [[ "$*" != *"--kv-transfer-config"* ]] && [[ "$*" != *"--kv_transfer_config"* ]]; then
          # KSERVE_KV_TRANSFER_ARGS is set as a container env var by the config template;
          # it is empty (no-op) when KV cache offloading is not configured.
          if [ -n "${KSERVE_KV_TRANSFER_ARGS:-}" ]; then
            # --kv-transfer-config with OffloadingConnector requires vLLM 0.22.0+ (vllm-project/vllm#40020).
            if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.22.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.22.0" ]; then
              KV_TRANSFER_ARGS="${KSERVE_KV_TRANSFER_ARGS}"
            fi
          fi
          # This template is only composed for a disaggregated P/D topology (spec.prefill set).
          # Decode is the KV consumer; without a connector here it recomputes prefill's KV.
          # Only inject when NIXL is importable. CPU and other non-NIXL engine images
          # raise RuntimeError("NIXL is not available") and never finish starting.
          NIXL_PY=$(command -v python3 || command -v python || true)
          if [ -n "${NIXL_PY}" ] && "${NIXL_PY}" -c "import nixl" >/dev/null 2>&1; then
            if [ -n "${KV_TRANSFER_ARGS}" ]; then
              # Offloading is a tier, not a transport: keep the P/D transfer next to it.
              KV_TRANSFER_FLAG="--kv-transfer-config '"
              OFFLOADING_CONNECTOR="${KV_TRANSFER_ARGS#"${KV_TRANSFER_FLAG}"}"
              KV_TRANSFER_ARGS="${KV_TRANSFER_FLAG}{\"kv_connector\":\"MultiConnector\",\"kv_role\":\"kv_both\",\"kv_connector_extra_config\":{\"connectors\":[{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_consumer\"},${OFFLOADING_CONNECTOR%?}]}}'"
              echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_consumer) with the OffloadingConnector"
            else
              KV_TRANSFER_ARGS="--kv-transfer-config '{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_consumer\"}'"
              echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_consumer)"
            fi
          else
            echo "[kv-transfer] NIXL not available, P/D KV transfer stays disabled"
          fi
        fi


        # The vLLM Rust frontend, forced on with VLLM_USE_RUST_FRONTEND (parsed by
        # vLLM as bool(int(value)); any non-zero integer selects it), exits at startup
        # when it receives an argument on its unsupported list instead of ignoring it.
        # --root-path is redundant for these pods: the router's catch-all rule rewrites
        # the /<namespace>/<name> prefix away before requests reach the pod.
        # Python-frontend launches keep the full argument set.
        ROOT_PATH_ARGS="--root-path /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}"
        SSL_REFRESH_ARGS="--enable-ssl-refresh"
        RUST_FRONTEND_ENV="$(printf '%s' "${VLLM_USE_RUST_FRONTEND:-0}" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')"
        # Matched as a decimal integer, never evaluated: $(( )) reads 08 and 09 as
        # octal and fails the launch, while vLLM's int() parse is decimal.
        if [[ "$RUST_FRONTEND_ENV" =~ ^[+-]?[0-9]+$ ]] && [[ ! "$RUST_FRONTEND_ENV" =~ ^[+-]?0+$ ]]; then
          ROOT_PATH_ARGS=""
          echo "[rust-frontend] skipping --root-path: the router rewrites the path prefix before it reaches the pod" >&2
          # The Rust frontend reloads certificates since vLLM 0.36.0 (vllm-project/vllm#47362).
          if [[ ! "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] || [ "$(printf '%s\n%s\n' "0.36.0" "${VLLM_VERSION}" | sort -V | head -1)" != "0.36.0" ]; then
            SSL_REFRESH_ARGS=""
            echo "[rust-frontend] skipping --enable-ssl-refresh: the Rust frontend reloads certificates only since vLLM 0.36.0" >&2
          fi
          # The Rust frontend has no tracing (vllm-project/vllm#44757). The controller adds these
          # flags for spec.tracing when it cannot see the variable: envFrom, valueFrom, image ENV.
          KEPT_ARGS=()
          while [ $# -gt 0 ]; do
            case "$1" in
              --otlp[-_]traces[-_]endpoint*|--collect[-_]detailed[-_]traces*)
                echo "[rust-frontend] warning: skipping ${1%%=*}: the Rust frontend does not support tracing, so vLLM sends no traces" >&2
                while [ $# -gt 1 ] && [[ "$2" != -* ]]; do shift; done
                ;;
              *) KEPT_ARGS+=("$1") ;;
            esac
            shift
          done
          set -- "${KEPT_ARGS[@]}"
        fi

        eval "exec vllm serve \
          ${KSERVE_MODEL_ARGS:-/mnt/models} \
          --served-model-name "{{ .Spec.Model.Name }}" "publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name }}" \
          --port 8200 \
          ${ROOT_PATH_ARGS} \
          {{- if and .Spec.Parallelism .Spec.Parallelism.Expert }}--enable-expert-parallel{{- end }} \
          {{- if and .Spec.Parallelism .Spec.Parallelism.Tensor }}--tensor-parallel-size {{ .Spec.Parallelism.Tensor }}{{- end }} \
          --data-parallel-size {{ or (and .Spec.Parallelism .Spec.Parallelism.Data) 1 }} \
          --data-parallel-size-local {{ or (and .Spec.Parallelism .Spec.Parallelism.DataLocal) 1 }} \
          --data-parallel-address ${DP_ADDRESS} \
          --data-parallel-rpc-port {{ if and .Spec.Parallelism .Spec.Parallelism.DataRPCPort }}{{ .Spec.Parallelism.DataRPCPort }}{{ else }}5555{{- end }} \
          {{ if gt (localDataParallelRanksV1 (and .Spec.Parallelism)) 1 }}--data-parallel-multi-port-external-lb --data-parallel-supervisor-port=8208 --data-parallel-start-rank $START_RANK{{ else }}--data-parallel-rank $START_RANK{{ end }} \
          ${ACCESS_LOG_ARGS} \
          ${SHUTDOWN_TIMEOUT_ARGS} \
          ${KV_TRANSFER_ARGS} \
          {{ if .GlobalConfig.EnableTLS }}${SSL_REFRESH_ARGS}{{- end }} \
          {{ if .GlobalConfig.EnableTLS }}--ssl-certfile /var/run/kserve/tls/tls.crt{{- end }} \
          {{ if .GlobalConfig.EnableTLS }}--ssl-keyfile /var/run/kserve/tls/tls.key{{- end }} \
          ${VLLM_ADDITIONAL_ARGS} \
          \"\$@\""
      - --
      env:
      - name: KSERVE_ARGS_CONFIG_VERSION
        value: "1"
      - name: KSERVE_KV_TRANSFER_ARGS
        value: ""
      - name: KSERVE_MODEL_ARGS
        value: ""
      - name: HOME
        value: /home
      - name: VLLM_LOGGING_LEVEL
        value: INFO
      - name: HF_HUB_CACHE
        value: /models
      - name: VLLM_NIXL_SIDE_CHANNEL_HOST
        valueFrom:
          fieldRef:
            fieldPath: status.podIP
      - name: VLLM_ENGINE_READY_TIMEOUT_S
        value: "3000"
      - name: VLLM_RANDOMIZE_DP_DUMMY_INPUTS
        value: "1"
      - name: VLLM_SKIP_P2P_CHECK
        value: "1"
      - name: NVIDIA_GDRCOPY
        value: enabled
      - name: GLOO_SOCKET_IFNAME
        value: eth0
      - name: NCCL_SOCKET_IFNAME
        value: eth0
      - name: CUDA_CACHE_PATH
        value: /var/cache/vllm/cuda
      - name: CCACHE_DIR
        value: /var/cache/vllm/ccache
      - name: VLLM_CACHE_ROOT
        value: /var/cache/vllm/vllm
      - name: FLASHINFER_WORKSPACE_BASE
        value: /var/cache/vllm/flashinfer
      image: vllm/vllm-openai:v0.34.0
      imagePullPolicy: IfNotPresent
      lifecycle:
        preStop:
          exec:
            command:
            - /bin/sleep
            - "15"
      livenessProbe:
        failureThreshold: 10
        httpGet:
          path: /health
          port: '{{ if gt (localDataParallelRanksV1 (and .Spec.Parallelism)) 1 }}dp-supervisor{{
            else }}dp-rank-0{{ end }}'
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        periodSeconds: 10
        timeoutSeconds: 1
      name: main
      ports:
      - containerPort: 8208
        name: dp-supervisor
        protocol: TCP
      - containerPort: 8200
        name: dp-rank-0
        protocol: TCP
      - containerPort: 8201
        name: dp-rank-1
        protocol: TCP
      - containerPort: 8202
        name: dp-rank-2
        protocol: TCP
      - containerPort: 8203
        name: dp-rank-3
        protocol: TCP
      - containerPort: 8204
        name: dp-rank-4
        protocol: TCP
      - containerPort: 8205
        name: dp-rank-5
        protocol: TCP
      - containerPort: 8206
        name: dp-rank-6
        protocol: TCP
      - containerPort: 8207
        name: dp-rank-7
        protocol: TCP
      readinessProbe:
        failureThreshold: 2
        httpGet:
          path: '{{ if gt (localDataParallelRanksV1 (and .Spec.Parallelism)) 1 }}/readyz{{
            else }}/health{{ end }}'
          port: '{{ if gt (localDataParallelRanksV1 (and .Spec.Parallelism)) 1 }}dp-supervisor{{
            else }}dp-rank-0{{ end }}'
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        periodSeconds: 1
        timeoutSeconds: 1
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          add:
          - IPC_LOCK
          - SYS_RAWIO
          - NET_RAW
          drop:
          - ALL
        readOnlyRootFilesystem: false
        runAsNonRoot: true
        runAsUser: 2000
        seccompProfile:
          type: RuntimeDefault
      startupProbe:
        failureThreshold: 60
        httpGet:
          path: /health
          port: '{{ if gt (localDataParallelRanksV1 (and .Spec.Parallelism)) 1 }}dp-supervisor{{
            else }}dp-rank-0{{ end }}'
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        periodSeconds: 10
      terminationMessagePath: /dev/termination-log
      terminationMessagePolicy: FallbackToLogsOnError
      volumeMounts:
      - mountPath: /home
        name: home
      - mountPath: /tmp
        name: tmp-dir
      - mountPath: /var/cache/vllm
        name: jit-cache
      - mountPath: /dev/shm
        name: dshm
      - mountPath: /models
        name: model-cache
      - mountPath: /var/run/kserve/tls
        name: tls-certs
        readOnly: true
    initContainers:
    - command:
      - /app/pd-sidecar
      - --port=8000
      - --model-server-port=8200
      - --data-parallel-size={{ or (and .Spec.Parallelism .Spec.Parallelism.DataLocal)
        1 }}
      - --kv-connector=nixlv2
      - --enable-ssrf-protection=true
      - --pool-group=inference.networking.k8s.io
      - --inference-pool={{ .GlobalConfig.InferencePoolNamespacedName }}
      - '{{ if .GlobalConfig.EnableTLS }}--secure-proxy=true{{else}}--secure-proxy=false{{-
        end }}'
      - '{{ if .GlobalConfig.EnableTLS }}--cert-path=/var/run/kserve/tls{{- end }}'
      - '{{ if .GlobalConfig.EnableTLS }}--enable-tls=decoder{{- end }}'
      - '{{ if .GlobalConfig.EnableTLS }}--enable-tls=prefiller{{- end }}'
      env:
      - name: KSERVE_TRACING_CONFIG_VERSION
        value: "1"
      - name: INFERENCE_POOL_NAMESPACE
        valueFrom:
          fieldRef:
            fieldPath: metadata.namespace
      - name: POD_IP
        valueFrom:
          fieldRef:
            fieldPath: status.podIP
      - name: SSL_CERT_DIR
        value: /var/run/kserve/tls:/var/run/secrets/kubernetes.io/serviceaccount:/etc/pki/tls/certs
      image: ghcr.io/llm-d/llm-d-router-disagg-sidecar:v1.1.0
      imagePullPolicy: IfNotPresent
      livenessProbe:
        failureThreshold: 3
        httpGet:
          path: /health
          port: routing-sidecar
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        initialDelaySeconds: 10
        periodSeconds: 10
        timeoutSeconds: 10
      name: llm-d-routing-sidecar
      ports:
      - containerPort: 8000
        name: routing-sidecar
        protocol: TCP
      - containerPort: 8001
        name: dp-proxy-1
        protocol: TCP
      - containerPort: 8002
        name: dp-proxy-2
        protocol: TCP
      - containerPort: 8003
        name: dp-proxy-3
        protocol: TCP
      - containerPort: 8004
        name: dp-proxy-4
        protocol: TCP
      - containerPort: 8005
        name: dp-proxy-5
        protocol: TCP
      - containerPort: 8006
        name: dp-proxy-6
        protocol: TCP
      - containerPort: 8007
        name: dp-proxy-7
        protocol: TCP
      readinessProbe:
        failureThreshold: 10
        httpGet:
          path: /health
          port: routing-sidecar
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        initialDelaySeconds: 10
        periodSeconds: 10
        timeoutSeconds: 5
      restartPolicy: Always
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop:
          - ALL
        readOnlyRootFilesystem: false
        runAsNonRoot: true
        seccompProfile:
          type: RuntimeDefault
      terminationMessagePath: /dev/termination-log
      terminationMessagePolicy: FallbackToLogsOnError
      volumeMounts:
      - mountPath: /var/run/kserve/tls
        name: tls-certs
        readOnly: true
    terminationGracePeriodSeconds: 60
    volumes:
    - emptyDir: {}
      name: home
    - emptyDir: {}
      name: tmp-dir
    - emptyDir: {}
      name: jit-cache
    - emptyDir:
        medium: Memory
        sizeLimit: 8Gi
      name: dshm
    - emptyDir: {}
      name: model-cache
    - name: tls-certs
      secret:
        secretName: '{{ ChildName .ObjectMeta.Name `-kserve-self-signed-certs` }}'
---
apiVersion: serving.kserve.io/v1alpha2
kind: LLMInferenceServiceConfig
metadata:
  name: kserve-config-llm-omni-template
  namespace: kserve
spec:
  template:
    containers:
    - image: docker.io/vllm/vllm-omni:v0.30.0
      name: main
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop:
          - ALL
        readOnlyRootFilesystem: true
        runAsNonRoot: false
        seccompProfile:
          type: RuntimeDefault
      startupProbe:
        failureThreshold: 120
        httpGet:
          path: /health
          port: 8000
        periodSeconds: 30
        timeoutSeconds: 10
---
apiVersion: serving.kserve.io/v1alpha2
kind: LLMInferenceServiceConfig
metadata:
  annotations:
    internal.serving.kserve.io/kv-cache-shm-percent-of-cpu: "120"
  name: kserve-config-llm-prefill-template
  namespace: kserve
spec:
  prefill:
    annotations:
      serving.kserve.io/model-based-routing-enabled: "true"
    labels:
      serving.kserve.io/llmisvc-revision: placeholder
    template:
      containers:
      - command:
        - /bin/bash
        - -c
        - |-
          if [ "$KSERVE_INFER_ROCE" = "true" ]; then
            echo "Trying to infer RoCE configs ... "
            grep -H . /sys/class/infiniband/*/ports/*/gids/* 2>/dev/null
            grep -H . /sys/class/infiniband/*/ports/*/gid_attrs/types/* 2>/dev/null

            cat /proc/driver/nvidia/params

            KSERVE_INFER_IB_GID_INDEX_GREP=${KSERVE_INFER_IB_GID_INDEX_GREP:-"RoCE v2"}

            echo "[Infer RoCE] Discovering active HCAs ..."
            active_hcas=()
            # Loop through all mlx5 devices found in sysfs
            for hca_dir in /sys/class/infiniband/mlx5_*; do
                # Ensure it's a directory before proceeding
                if [ -d "$hca_dir" ]; then
                    hca_name=$(basename "$hca_dir")
                    port_state_file="$hca_dir/ports/1/state" # Assume port 1
                    type_file="$hca_dir/ports/1/gid_attrs/types/*"

                    echo "[Infer RoCE] Check if the port state file ${port_state_file} exists and contains 'ACTIVE'"
                    if [ -f "$port_state_file" ] && grep -q "ACTIVE" "$port_state_file" && grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" ${type_file} 2>/dev/null; then
                        echo "[Infer RoCE] Found active HCA: $hca_name"
                        active_hcas+=("$hca_name")
                    else
                        echo "[Infer RoCE] Skipping inactive or down HCA: $hca_name"
                    fi
                fi
            done

            # Check if we found any active HCAs
            if [ ${#active_hcas[@]} -gt 0 ]; then
                # Join the array elements with a comma
                hca_port_pairs=()
                for hca in "${active_hcas[@]}"; do
                  hca_port_pairs+=("${hca}:1")
                done

                active_hca_list=$(IFS=,; echo "${active_hcas[*]}")
                hca_port_pairs_list=$(IFS=,; echo "${hca_port_pairs[*]}")
                echo "[Infer RoCE] Setting active HCAs: ${active_hca_list}"
                export NCCL_IB_HCA=${NCCL_IB_HCA:-${active_hca_list}}
                export NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST:-${hca_port_pairs_list}}
                export UCX_NET_DEVICES=${UCX_NET_DEVICES:-${hca_port_pairs_list}}

                echo "[Infer RoCE] NCCL_IB_HCA=${NCCL_IB_HCA}"
                echo "[Infer RoCE] NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST}"
                echo "[Infer RoCE] UCX_NET_DEVICES=${UCX_NET_DEVICES}"
            else
                echo "[Infer RoCE] WARNING: No active RoCE HCAs found. NCCL_IB_HCA will not be set."
            fi

            if [ ${#active_hcas[@]} -gt 0 ]; then
                echo "[Infer RoCE] Finding GID_INDEX for each active HCA (SR-IOV compatible)..."

                # For SR-IOV environments, find the most common IPv4 RoCE v2 GID index across all HCAs
                declare -A gid_index_count
                declare -A hca_gid_index

                for hca_name in "${active_hcas[@]}"; do
                    echo "[Infer RoCE] Processing HCA: ${hca_name}"

                    # Find all RoCE v2 IPv4 GIDs for this HCA and count by index
                    for tpath in /sys/class/infiniband/${hca_name}/ports/1/gid_attrs/types/*; do
                        if grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" "$tpath" 2>/dev/null; then
                            idx=$(basename "$tpath")
                            gid_file="/sys/class/infiniband/${hca_name}/ports/1/gids/${idx}"
                            # Check for IPv4 GID (contains ffff:)
                            if [ -f "$gid_file" ] && grep -q "ffff:" "$gid_file"; then
                                gid_value=$(cat "$gid_file" 2>/dev/null || echo "")
                                echo "[Infer RoCE] Found IPv4 RoCE v2 GID for ${hca_name}: index=${idx}, gid=${gid_value}"
                                hca_gid_index["${hca_name}"]="${idx}"
                                gid_index_count["${idx}"]=$((${gid_index_count["${idx}"]} + 1))
                                break  # Use first found IPv4 GID per HCA
                            fi
                        fi
                    done
                done

                # Find the most common GID index (most likely to be consistent across nodes)
                best_gid_index=""
                max_count=0
                for idx in "${!gid_index_count[@]}"; do
                    count=${gid_index_count["${idx}"]}
                    echo "[Infer RoCE] GID_INDEX ${idx} found on ${count} HCAs"
                    if [ $count -gt $max_count ]; then
                        max_count=$count
                        best_gid_index="$idx"
                    fi
                done

                # Use deterministic fallback if tied - prefer index 3 (SR-IOV standard)
                if [ ${#gid_index_count[@]} -gt 1 ]; then
                    echo "[Infer RoCE] Multiple GID indices found, selecting most common: ${best_gid_index}"
                    # If there's a tie, prefer index 3 as it's most common in SR-IOV setups
                    if [ -n "${gid_index_count['3']}" ] && [ "${gid_index_count['3']}" -eq "$max_count" ]; then
                        best_gid_index="3"
                        echo "[Infer RoCE] Using deterministic fallback: GID_INDEX=3 (SR-IOV standard)"
                    fi
                fi

                # Check if GID_INDEX is already set via environment variables
                if [ -n "${NCCL_IB_GID_INDEX}" ]; then
                    echo "[Infer RoCE] Using pre-configured NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX} from environment"
                    export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                    export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                    echo "[Infer RoCE] Using pre-configured GID_INDEX=${NCCL_IB_GID_INDEX} for NCCL, NVSHMEM, and UCX"
                elif [ -n "$best_gid_index" ]; then
                    echo "[Infer RoCE] Selected GID_INDEX: ${best_gid_index} (found on ${max_count} HCAs)"

                    export NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX:-$best_gid_index}
                    export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$best_gid_index}
                    export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$best_gid_index}

                    echo "[Infer RoCE] Exported GID_INDEX=${best_gid_index} for NCCL, NVSHMEM, and UCX"
                else
                    echo "[Infer RoCE] ERROR: No valid IPv4 ${KSERVE_INFER_IB_GID_INDEX_GREP} GID_INDEX found on any HCA."
                fi
            else
                echo "[Infer RoCE] No active HCAs found, skipping GID_INDEX inference."
            fi
          fi

          # --disable-access-log-for-endpoints landed in vLLM 0.16.0 (vllm-project/vllm#30011).
          # Older versions still need the blanket --disable-uvicorn-access-log.
          ACCESS_LOG_ARGS="--disable-uvicorn-access-log"
          VLLM_VERSION=$(vllm --version 2>/dev/null | tail -1 | awk '{print $NF}')
          echo "[access-log-detect] vllm version='${VLLM_VERSION}'"
          if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.16.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.16.0" ]; then
            ACCESS_LOG_ARGS="--disable-access-log-for-endpoints /health,/metrics,/ping"
          fi
          echo "[access-log-detect] selected ACCESS_LOG_ARGS='${ACCESS_LOG_ARGS}'"

          {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}# Probe the flag itself because product images may report a product version.
          TLS_CIPHER_ARGS=""
          # --ssl-ciphers was added in vLLM 0.15.0; keep the probe for product builds with differing flags.
          if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.15.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.15.0" ]; then
            TLS_CIPHER_HELP="$(vllm serve --help=all 2>&1 || true)"
            case "${TLS_CIPHER_HELP}" in
              *--ssl-ciphers*) TLS_CIPHER_ARGS="--ssl-ciphers {{ .GlobalConfig.TLSCipherSuitesOpenSSL }}" ;;
              *) echo "[tls-profile] warning: this vLLM does not support --ssl-ciphers; continuing without the configured cipher policy" >&2 ;;
            esac
          else
            echo "[tls-profile] warning: vLLM ${VLLM_VERSION} is older than 0.15.0 and does not support --ssl-ciphers; continuing without the configured cipher policy" >&2
          fi
          {{ end }}

          # --shutdown-timeout landed in vLLM 0.18.0 (vllm-project/vllm#36666).
          SHUTDOWN_TIMEOUT_ARGS=""
          if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.18.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.18.0" ]; then
            SHUTDOWN_TIMEOUT_ARGS="--shutdown-timeout {{ if .Spec.Prefill }}{{ shutdownTimeout .Spec.Prefill.Template 15 }}{{ else }}{{ shutdownTimeout nil 15 }}{{ end }}"
          fi

          # A user-supplied --kv-transfer-config always wins; KServe only fills the flag when it is unset.
          KV_TRANSFER_ARGS=""
          if [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv-transfer-config"* ]] && [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv_transfer_config"* ]] && [[ "$*" != *"--kv-transfer-config"* ]] && [[ "$*" != *"--kv_transfer_config"* ]]; then
            # KSERVE_KV_TRANSFER_ARGS is set as a container env var by the config template;
            # it is empty (no-op) when KV cache offloading is not configured.
            if [ -n "${KSERVE_KV_TRANSFER_ARGS:-}" ]; then
              # --kv-transfer-config with OffloadingConnector requires vLLM 0.22.0+ (vllm-project/vllm#40020).
              if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.22.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.22.0" ]; then
                KV_TRANSFER_ARGS="${KSERVE_KV_TRANSFER_ARGS}"
              fi
            fi
            # This template is only composed for a disaggregated P/D topology (spec.prefill set).
            # Prefill is the KV producer; without a connector here decode has nothing to fetch.
            # Only inject when NIXL is importable. CPU and other non-NIXL engine images
            # raise RuntimeError("NIXL is not available") and never finish starting.
            NIXL_PY=$(command -v python3 || command -v python || true)
            if [ -n "${NIXL_PY}" ] && "${NIXL_PY}" -c "import nixl" >/dev/null 2>&1; then
              if [ -n "${KV_TRANSFER_ARGS}" ]; then
                # Offloading is a tier, not a transport: keep the P/D transfer next to it.
                KV_TRANSFER_FLAG="--kv-transfer-config '"
                OFFLOADING_CONNECTOR="${KV_TRANSFER_ARGS#"${KV_TRANSFER_FLAG}"}"
                KV_TRANSFER_ARGS="${KV_TRANSFER_FLAG}{\"kv_connector\":\"MultiConnector\",\"kv_role\":\"kv_both\",\"kv_connector_extra_config\":{\"connectors\":[{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_producer\"},${OFFLOADING_CONNECTOR%?}]}}'"
                echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_producer) with the OffloadingConnector"
              else
                KV_TRANSFER_ARGS="--kv-transfer-config '{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_producer\"}'"
                echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_producer)"
              fi
            else
              echo "[kv-transfer] NIXL not available, P/D KV transfer stays disabled"
            fi
          fi


          # The vLLM Rust frontend, forced on with VLLM_USE_RUST_FRONTEND (parsed by
          # vLLM as bool(int(value)); any non-zero integer selects it), exits at startup
          # when it receives an argument on its unsupported list instead of ignoring it.
          # --root-path is redundant for these pods: the router's catch-all rule rewrites
          # the /<namespace>/<name> prefix away before requests reach the pod.
          # Python-frontend launches keep the full argument set.
          ROOT_PATH_ARGS="--root-path /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}"
          SSL_REFRESH_ARGS="--enable-ssl-refresh"
          RUST_FRONTEND_ENV="$(printf '%s' "${VLLM_USE_RUST_FRONTEND:-0}" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')"
          # Matched as a decimal integer, never evaluated: $(( )) reads 08 and 09 as
          # octal and fails the launch, while vLLM's int() parse is decimal.
          if [[ "$RUST_FRONTEND_ENV" =~ ^[+-]?[0-9]+$ ]] && [[ ! "$RUST_FRONTEND_ENV" =~ ^[+-]?0+$ ]]; then
            ROOT_PATH_ARGS=""
            echo "[rust-frontend] skipping --root-path: the router rewrites the path prefix before it reaches the pod" >&2
            # The Rust frontend reloads certificates since vLLM 0.36.0 (vllm-project/vllm#47362).
            if [[ ! "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] || [ "$(printf '%s\n%s\n' "0.36.0" "${VLLM_VERSION}" | sort -V | head -1)" != "0.36.0" ]; then
              SSL_REFRESH_ARGS=""
              echo "[rust-frontend] skipping --enable-ssl-refresh: the Rust frontend reloads certificates only since vLLM 0.36.0" >&2
            fi
            # The Rust frontend has no tracing (vllm-project/vllm#44757). The controller adds these
            # flags for spec.tracing when it cannot see the variable: envFrom, valueFrom, image ENV.
            KEPT_ARGS=()
            while [ $# -gt 0 ]; do
              case "$1" in
                --otlp[-_]traces[-_]endpoint*|--collect[-_]detailed[-_]traces*)
                  echo "[rust-frontend] warning: skipping ${1%%=*}: the Rust frontend does not support tracing, so vLLM sends no traces" >&2
                  while [ $# -gt 1 ] && [[ "$2" != -* ]]; do shift; done
                  ;;
                *) KEPT_ARGS+=("$1") ;;
              esac
              shift
            done
            set -- "${KEPT_ARGS[@]}"
          fi

          eval "exec vllm serve ${KSERVE_MODEL_ARGS:-/mnt/models} \
            --served-model-name "{{ .Spec.Model.Name }}" \
            --port 8000 \
            ${ROOT_PATH_ARGS} \
            ${ACCESS_LOG_ARGS} \
            ${SHUTDOWN_TIMEOUT_ARGS} \
            ${KV_TRANSFER_ARGS} \
            {{- if and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.Tensor }} --tensor-parallel-size {{ .Spec.Prefill.Parallelism.Tensor }}{{- end }} \
            {{ if .GlobalConfig.EnableTLS }}${SSL_REFRESH_ARGS}{{- end }} \
            {{ if .GlobalConfig.EnableTLS }}--ssl-certfile /var/run/kserve/tls/tls.crt{{- end }} \
            {{ if .GlobalConfig.EnableTLS }}--ssl-keyfile /var/run/kserve/tls/tls.key{{- end }} \
            {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}${TLS_CIPHER_ARGS}{{- end }} \
            ${VLLM_ADDITIONAL_ARGS} \
            \"\$@\""
        - --
        env:
        - name: KSERVE_ARGS_CONFIG_VERSION
          value: "1"
        - name: KSERVE_KV_TRANSFER_ARGS
          value: ""
        - name: KSERVE_MODEL_ARGS
          value: ""
        - name: HOME
          value: /home
        - name: VLLM_LOGGING_LEVEL
          value: INFO
        - name: HF_HUB_CACHE
          value: /models
        - name: VLLM_NIXL_SIDE_CHANNEL_HOST
          valueFrom:
            fieldRef:
              fieldPath: status.podIP
        image: vllm/vllm-openai:v0.34.0
        imagePullPolicy: IfNotPresent
        lifecycle:
          preStop:
            exec:
              command:
              - /bin/sleep
              - "15"
        livenessProbe:
          failureThreshold: 10
          httpGet:
            path: /health
            port: 8000
            scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
          periodSeconds: 10
          timeoutSeconds: 1
        name: main
        ports:
        - containerPort: 8000
          protocol: TCP
        readinessProbe:
          failureThreshold: 2
          httpGet:
            path: /health
            port: 8000
            scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
          periodSeconds: 1
          timeoutSeconds: 1
        securityContext:
          allowPrivilegeEscalation: false
          capabilities:
            drop:
            - ALL
          readOnlyRootFilesystem: false
          runAsNonRoot: true
          runAsUser: 2000
          seccompProfile:
            type: RuntimeDefault
        startupProbe:
          failureThreshold: 60
          httpGet:
            path: /health
            port: 8000
            scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
          periodSeconds: 10
        terminationMessagePath: /dev/termination-log
        terminationMessagePolicy: File
        volumeMounts:
        - mountPath: /home
          name: home
        - mountPath: /tmp
          name: tmp-dir
        - mountPath: /dev/shm
          name: dshm
        - mountPath: /models
          name: model-cache
        - mountPath: /var/run/kserve/tls
          name: tls-certs
          readOnly: true
      terminationGracePeriodSeconds: 60
      volumes:
      - emptyDir: {}
        name: home
      - emptyDir: {}
        name: tmp-dir
      - emptyDir:
          medium: Memory
          sizeLimit: 1Gi
        name: dshm
      - emptyDir: {}
        name: model-cache
      - name: tls-certs
        secret:
          secretName: '{{ ChildName .ObjectMeta.Name `-kserve-self-signed-certs` }}'
---
apiVersion: serving.kserve.io/v1alpha2
kind: LLMInferenceServiceConfig
metadata:
  annotations:
    internal.serving.kserve.io/kv-cache-shm-percent-of-cpu: "120"
  name: kserve-config-llm-prefill-worker-data-parallel
  namespace: kserve
spec:
  prefill:
    annotations:
      serving.kserve.io/model-based-routing-enabled: "true"
    labels:
      serving.kserve.io/llmisvc-revision: placeholder
    template:
      containers:
      - command:
        - /bin/bash
        - -c
        - |-
          # In some versions, ZMQ bind doesn't resolve the address through DNS
          # Retry DP_ADDRESS resolution (configurable attempts, default 30)
          RESOLVE_ATTEMPTS=${DP_ADDRESS_RESOLVE_ATTEMPTS:-30}
          for ((i=1; i<=RESOLVE_ATTEMPTS; i++)); do
            DP_ADDRESS=$(getent hosts ${LWS_LEADER_ADDRESS} | cut -d' ' -f1)
            if [ -n "$DP_ADDRESS" ]; then
              echo "DP_ADDRESS=${DP_ADDRESS} (resolved on attempt $i)"
              break
            else
              echo "DP_ADDRESS resolution failed on attempt $i, retrying..."
              sleep 1
            fi
          done

          if [ -z "$DP_ADDRESS" ]; then
            echo "WARNING: Failed to resolve DP_ADDRESS after ${RESOLVE_ATTEMPTS} attempts, falling back to LWS_LEADER_ADDRESS"
            DP_ADDRESS=${LWS_LEADER_ADDRESS}
            echo "DP_ADDRESS=${DP_ADDRESS} (fallback)"
          fi

          if [ "$KSERVE_INFER_ROCE" = "true" ]; then
            echo "Trying to infer RoCE configs ... "
            grep -H . /sys/class/infiniband/*/ports/*/gids/* 2>/dev/null
            grep -H . /sys/class/infiniband/*/ports/*/gid_attrs/types/* 2>/dev/null

            cat /proc/driver/nvidia/params

            KSERVE_INFER_IB_GID_INDEX_GREP=${KSERVE_INFER_IB_GID_INDEX_GREP:-"RoCE v2"}

            echo "[Infer RoCE] Discovering active HCAs ..."
            active_hcas=()
            # Loop through all mlx5 devices found in sysfs
            for hca_dir in /sys/class/infiniband/mlx5_*; do
                # Ensure it's a directory before proceeding
                if [ -d "$hca_dir" ]; then
                    hca_name=$(basename "$hca_dir")
                    port_state_file="$hca_dir/ports/1/state" # Assume port 1
                    type_file="$hca_dir/ports/1/gid_attrs/types/*"

                    echo "[Infer RoCE] Check if the port state file ${port_state_file} exists and contains 'ACTIVE'"
                    if [ -f "$port_state_file" ] && grep -q "ACTIVE" "$port_state_file" && grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" ${type_file} 2>/dev/null; then
                        echo "[Infer RoCE] Found active HCA: $hca_name"
                        active_hcas+=("$hca_name")
                    else
                        echo "[Infer RoCE] Skipping inactive or down HCA: $hca_name"
                    fi
                fi
            done

            # Check if we found any active HCAs
            if [ ${#active_hcas[@]} -gt 0 ]; then
                # Join the array elements with a comma
                hca_port_pairs=()
                for hca in "${active_hcas[@]}"; do
                  hca_port_pairs+=("${hca}:1")
                done

                active_hca_list=$(IFS=,; echo "${active_hcas[*]}")
                hca_port_pairs_list=$(IFS=,; echo "${hca_port_pairs[*]}")
                echo "[Infer RoCE] Setting active HCAs: ${active_hca_list}"
                export NCCL_IB_HCA=${NCCL_IB_HCA:-${active_hca_list}}
                export NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST:-${hca_port_pairs_list}}
                export UCX_NET_DEVICES=${UCX_NET_DEVICES:-${hca_port_pairs_list}}

                echo "[Infer RoCE] NCCL_IB_HCA=${NCCL_IB_HCA}"
                echo "[Infer RoCE] NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST}"
                echo "[Infer RoCE] UCX_NET_DEVICES=${UCX_NET_DEVICES}"
            else
                echo "[Infer RoCE] WARNING: No active RoCE HCAs found. NCCL_IB_HCA will not be set."
            fi

            if [ ${#active_hcas[@]} -gt 0 ]; then
                echo "[Infer RoCE] Finding GID_INDEX for each active HCA (SR-IOV compatible)..."

                # For SR-IOV environments, find the most common IPv4 RoCE v2 GID index across all HCAs
                declare -A gid_index_count
                declare -A hca_gid_index

                for hca_name in "${active_hcas[@]}"; do
                    echo "[Infer RoCE] Processing HCA: ${hca_name}"

                    # Find all RoCE v2 IPv4 GIDs for this HCA and count by index
                    for tpath in /sys/class/infiniband/${hca_name}/ports/1/gid_attrs/types/*; do
                        if grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" "$tpath" 2>/dev/null; then
                            idx=$(basename "$tpath")
                            gid_file="/sys/class/infiniband/${hca_name}/ports/1/gids/${idx}"
                            # Check for IPv4 GID (contains ffff:)
                            if [ -f "$gid_file" ] && grep -q "ffff:" "$gid_file"; then
                                gid_value=$(cat "$gid_file" 2>/dev/null || echo "")
                                echo "[Infer RoCE] Found IPv4 RoCE v2 GID for ${hca_name}: index=${idx}, gid=${gid_value}"
                                hca_gid_index["${hca_name}"]="${idx}"
                                gid_index_count["${idx}"]=$((${gid_index_count["${idx}"]} + 1))
                                break  # Use first found IPv4 GID per HCA
                            fi
                        fi
                    done
                done

                # Find the most common GID index (most likely to be consistent across nodes)
                best_gid_index=""
                max_count=0
                for idx in "${!gid_index_count[@]}"; do
                    count=${gid_index_count["${idx}"]}
                    echo "[Infer RoCE] GID_INDEX ${idx} found on ${count} HCAs"
                    if [ $count -gt $max_count ]; then
                        max_count=$count
                        best_gid_index="$idx"
                    fi
                done

                # Use deterministic fallback if tied - prefer index 3 (SR-IOV standard)
                if [ ${#gid_index_count[@]} -gt 1 ]; then
                    echo "[Infer RoCE] Multiple GID indices found, selecting most common: ${best_gid_index}"
                    # If there's a tie, prefer index 3 as it's most common in SR-IOV setups
                    if [ -n "${gid_index_count['3']}" ] && [ "${gid_index_count['3']}" -eq "$max_count" ]; then
                        best_gid_index="3"
                        echo "[Infer RoCE] Using deterministic fallback: GID_INDEX=3 (SR-IOV standard)"
                    fi
                fi

                # Check if GID_INDEX is already set via environment variables
                if [ -n "${NCCL_IB_GID_INDEX}" ]; then
                    echo "[Infer RoCE] Using pre-configured NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX} from environment"
                    export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                    export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                    echo "[Infer RoCE] Using pre-configured GID_INDEX=${NCCL_IB_GID_INDEX} for NCCL, NVSHMEM, and UCX"
                elif [ -n "$best_gid_index" ]; then
                    echo "[Infer RoCE] Selected GID_INDEX: ${best_gid_index} (found on ${max_count} HCAs)"

                    export NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX:-$best_gid_index}
                    export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$best_gid_index}
                    export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$best_gid_index}

                    echo "[Infer RoCE] Exported GID_INDEX=${best_gid_index} for NCCL, NVSHMEM, and UCX"
                else
                    echo "[Infer RoCE] ERROR: No valid IPv4 ${KSERVE_INFER_IB_GID_INDEX_GREP} GID_INDEX found on any HCA."
                fi
            else
                echo "[Infer RoCE] No active HCAs found, skipping GID_INDEX inference."
            fi
          fi

          START_RANK=0

          # --disable-access-log-for-endpoints landed in vLLM 0.16.0 (vllm-project/vllm#30011).
          # Older versions still need the blanket --disable-uvicorn-access-log.
          ACCESS_LOG_ARGS="--disable-uvicorn-access-log"
          VLLM_VERSION=$(vllm --version 2>/dev/null | tail -1 | awk '{print $NF}')
          echo "[access-log-detect] vllm version='${VLLM_VERSION}'"
          if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.16.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.16.0" ]; then
            ACCESS_LOG_ARGS="--disable-access-log-for-endpoints /health,/metrics,/ping"
          fi
          echo "[access-log-detect] selected ACCESS_LOG_ARGS='${ACCESS_LOG_ARGS}'"

          # --shutdown-timeout landed in vLLM 0.18.0 (vllm-project/vllm#36666).
          SHUTDOWN_TIMEOUT_ARGS=""
          if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.18.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.18.0" ]; then
            SHUTDOWN_TIMEOUT_ARGS="--shutdown-timeout {{ if .Spec.Prefill }}{{ shutdownTimeout .Spec.Prefill.Template 15 }}{{ else }}{{ shutdownTimeout nil 15 }}{{ end }}"
          fi

          # A user-supplied --kv-transfer-config always wins; KServe only fills the flag when it is unset.
          KV_TRANSFER_ARGS=""
          if [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv-transfer-config"* ]] && [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv_transfer_config"* ]] && [[ "$*" != *"--kv-transfer-config"* ]] && [[ "$*" != *"--kv_transfer_config"* ]]; then
            # KSERVE_KV_TRANSFER_ARGS is set as a container env var by the config template;
            # it is empty (no-op) when KV cache offloading is not configured.
            if [ -n "${KSERVE_KV_TRANSFER_ARGS:-}" ]; then
              # --kv-transfer-config with OffloadingConnector requires vLLM 0.22.0+ (vllm-project/vllm#40020).
              if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.22.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.22.0" ]; then
                KV_TRANSFER_ARGS="${KSERVE_KV_TRANSFER_ARGS}"
              fi
            fi
            # This template is only composed for a disaggregated P/D topology (spec.prefill set).
            # Prefill is the KV producer; without a connector here decode has nothing to fetch.
            # Only inject when NIXL is importable. CPU and other non-NIXL engine images
            # raise RuntimeError("NIXL is not available") and never finish starting.
            NIXL_PY=$(command -v python3 || command -v python || true)
            if [ -n "${NIXL_PY}" ] && "${NIXL_PY}" -c "import nixl" >/dev/null 2>&1; then
              if [ -n "${KV_TRANSFER_ARGS}" ]; then
                # Offloading is a tier, not a transport: keep the P/D transfer next to it.
                KV_TRANSFER_FLAG="--kv-transfer-config '"
                OFFLOADING_CONNECTOR="${KV_TRANSFER_ARGS#"${KV_TRANSFER_FLAG}"}"
                KV_TRANSFER_ARGS="${KV_TRANSFER_FLAG}{\"kv_connector\":\"MultiConnector\",\"kv_role\":\"kv_both\",\"kv_connector_extra_config\":{\"connectors\":[{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_producer\"},${OFFLOADING_CONNECTOR%?}]}}'"
                echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_producer) with the OffloadingConnector"
              else
                KV_TRANSFER_ARGS="--kv-transfer-config '{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_producer\"}'"
                echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_producer)"
              fi
            else
              echo "[kv-transfer] NIXL not available, P/D KV transfer stays disabled"
            fi
          fi


          # The vLLM Rust frontend, forced on with VLLM_USE_RUST_FRONTEND (parsed by
          # vLLM as bool(int(value)); any non-zero integer selects it), exits at startup
          # when it receives an argument on its unsupported list instead of ignoring it.
          # --root-path is redundant for these pods: the router's catch-all rule rewrites
          # the /<namespace>/<name> prefix away before requests reach the pod.
          # Python-frontend launches keep the full argument set.
          ROOT_PATH_ARGS="--root-path /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}"
          SSL_REFRESH_ARGS="--enable-ssl-refresh"
          RUST_FRONTEND_ENV="$(printf '%s' "${VLLM_USE_RUST_FRONTEND:-0}" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')"
          # Matched as a decimal integer, never evaluated: $(( )) reads 08 and 09 as
          # octal and fails the launch, while vLLM's int() parse is decimal.
          if [[ "$RUST_FRONTEND_ENV" =~ ^[+-]?[0-9]+$ ]] && [[ ! "$RUST_FRONTEND_ENV" =~ ^[+-]?0+$ ]]; then
            ROOT_PATH_ARGS=""
            echo "[rust-frontend] skipping --root-path: the router rewrites the path prefix before it reaches the pod" >&2
            # The Rust frontend reloads certificates since vLLM 0.36.0 (vllm-project/vllm#47362).
            if [[ ! "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] || [ "$(printf '%s\n%s\n' "0.36.0" "${VLLM_VERSION}" | sort -V | head -1)" != "0.36.0" ]; then
              SSL_REFRESH_ARGS=""
              echo "[rust-frontend] skipping --enable-ssl-refresh: the Rust frontend reloads certificates only since vLLM 0.36.0" >&2
            fi
            # The Rust frontend has no tracing (vllm-project/vllm#44757). The controller adds these
            # flags for spec.tracing when it cannot see the variable: envFrom, valueFrom, image ENV.
            KEPT_ARGS=()
            while [ $# -gt 0 ]; do
              case "$1" in
                --otlp[-_]traces[-_]endpoint*|--collect[-_]detailed[-_]traces*)
                  echo "[rust-frontend] warning: skipping ${1%%=*}: the Rust frontend does not support tracing, so vLLM sends no traces" >&2
                  while [ $# -gt 1 ] && [[ "$2" != -* ]]; do shift; done
                  ;;
                *) KEPT_ARGS+=("$1") ;;
              esac
              shift
            done
            set -- "${KEPT_ARGS[@]}"
          fi

          {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}TLS_CIPHER_ARGS=""
          if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.15.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.15.0" ]; then
            TLS_CIPHER_HELP="$(vllm serve --help=all 2>&1 || true)"
            case "${TLS_CIPHER_HELP}" in
              *--ssl-ciphers*) TLS_CIPHER_ARGS="--ssl-ciphers {{ .GlobalConfig.TLSCipherSuitesOpenSSL }}" ;;
              *) echo "[tls-profile] warning: this vLLM does not support --ssl-ciphers; continuing without the configured cipher policy" >&2 ;;
            esac
          else
            echo "[tls-profile] warning: vLLM ${VLLM_VERSION} is older than 0.15.0 and does not support --ssl-ciphers; continuing without the configured cipher policy" >&2
          fi
          {{ end }}eval "exec vllm serve \
            ${KSERVE_MODEL_ARGS:-/mnt/models} \
            --served-model-name "{{ .Spec.Model.Name }}" "publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name }}" \
            --port 8000 \
            ${ROOT_PATH_ARGS} \
            --api-server-count ${VLLM_API_SERVER_COUNT:-8} \
            {{- if and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.Expert -}}--enable-expert-parallel{{- end }} \
            {{- if and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.Tensor -}}--tensor-parallel-size {{ .Spec.Prefill.Parallelism.Tensor }}{{- end }} \
            --data-parallel-size {{ or (and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.Data) 1 }} \
            --data-parallel-size-local {{ or (and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.DataLocal) 1 }} \
            --data-parallel-address ${DP_ADDRESS} \
            --data-parallel-rpc-port {{ if and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.DataRPCPort }}{{ .Spec.Prefill.Parallelism.DataRPCPort }}{{ else }}5555{{- end }} \
            --data-parallel-start-rank $START_RANK \
            ${ACCESS_LOG_ARGS} \
            ${SHUTDOWN_TIMEOUT_ARGS} \
            ${KV_TRANSFER_ARGS} \
            {{ if .GlobalConfig.EnableTLS }}${SSL_REFRESH_ARGS}{{- end }} \
            {{ if .GlobalConfig.EnableTLS }}--ssl-certfile /var/run/kserve/tls/tls.crt{{- end }} \
            {{ if .GlobalConfig.EnableTLS }}--ssl-keyfile /var/run/kserve/tls/tls.key{{- end }} \
            {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}${TLS_CIPHER_ARGS}{{- end }} \
            ${VLLM_ADDITIONAL_ARGS} \
            \"\$@\""
        - --
        env:
        - name: KSERVE_ARGS_CONFIG_VERSION
          value: "1"
        - name: KSERVE_KV_TRANSFER_ARGS
          value: ""
        - name: KSERVE_MODEL_ARGS
          value: ""
        - name: HOME
          value: /home
        - name: VLLM_LOGGING_LEVEL
          value: INFO
        - name: HF_HUB_CACHE
          value: /models
        - name: VLLM_NIXL_SIDE_CHANNEL_HOST
          valueFrom:
            fieldRef:
              fieldPath: status.podIP
        image: vllm/vllm-openai:v0.34.0
        imagePullPolicy: IfNotPresent
        lifecycle:
          preStop:
            exec:
              command:
              - /bin/sleep
              - "15"
        livenessProbe:
          failureThreshold: 10
          httpGet:
            path: /health
            port: 8000
            scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
          periodSeconds: 10
          timeoutSeconds: 1
        name: main
        ports:
        - containerPort: 8000
          protocol: TCP
        readinessProbe:
          failureThreshold: 2
          httpGet:
            path: /health
            port: 8000
            scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
          periodSeconds: 1
          timeoutSeconds: 1
        securityContext:
          allowPrivilegeEscalation: false
          capabilities:
            add:
            - IPC_LOCK
            - SYS_RAWIO
            - NET_RAW
            drop:
            - ALL
          readOnlyRootFilesystem: false
          runAsNonRoot: true
          runAsUser: 2000
          seccompProfile:
            type: RuntimeDefault
        startupProbe:
          failureThreshold: 60
          httpGet:
            path: /health
            port: 8000
            scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
          periodSeconds: 10
        terminationMessagePath: /dev/termination-log
        terminationMessagePolicy: FallbackToLogsOnError
        volumeMounts:
        - mountPath: /home
          name: home
        - mountPath: /tmp
          name: tmp-dir
        - mountPath: /dev/shm
          name: dshm
        - mountPath: /models
          name: model-cache
        - mountPath: /var/run/kserve/tls
          name: tls-certs
          readOnly: true
      terminationGracePeriodSeconds: 60
      volumes:
      - emptyDir: {}
        name: home
      - emptyDir: {}
        name: tmp-dir
      - emptyDir:
          medium: Memory
          sizeLimit: 8Gi
        name: dshm
      - emptyDir: {}
        name: model-cache
      - name: tls-certs
        secret:
          secretName: '{{ ChildName .ObjectMeta.Name `-kserve-self-signed-certs` }}'
    worker:
      containers:
      - command:
        - /bin/bash
        - -c
        - |-
          # In some versions, ZMQ bind doesn't resolve the address through DNS
          # Retry DP_ADDRESS resolution (configurable attempts, default 30)
          RESOLVE_ATTEMPTS=${DP_ADDRESS_RESOLVE_ATTEMPTS:-30}
          for ((i=1; i<=RESOLVE_ATTEMPTS; i++)); do
            DP_ADDRESS=$(getent hosts ${LWS_LEADER_ADDRESS} | cut -d' ' -f1)
            if [ -n "$DP_ADDRESS" ]; then
              echo "DP_ADDRESS=${DP_ADDRESS} (resolved on attempt $i)"
              break
            else
              echo "DP_ADDRESS resolution failed on attempt $i, retrying..."
              sleep 1
            fi
          done

          if [ -z "$DP_ADDRESS" ]; then
            echo "WARNING: Failed to resolve DP_ADDRESS after ${RESOLVE_ATTEMPTS} attempts, falling back to LWS_LEADER_ADDRESS"
            DP_ADDRESS=${LWS_LEADER_ADDRESS}
            echo "DP_ADDRESS=${DP_ADDRESS} (fallback)"
          fi

          if [ "$KSERVE_INFER_ROCE" = "true" ]; then
            echo "Trying to infer RoCE configs ... "
            grep -H . /sys/class/infiniband/*/ports/*/gids/* 2>/dev/null
            grep -H . /sys/class/infiniband/*/ports/*/gid_attrs/types/* 2>/dev/null

            cat /proc/driver/nvidia/params

            KSERVE_INFER_IB_GID_INDEX_GREP=${KSERVE_INFER_IB_GID_INDEX_GREP:-"RoCE v2"}

            echo "[Infer RoCE] Discovering active HCAs ..."
            active_hcas=()
            # Loop through all mlx5 devices found in sysfs
            for hca_dir in /sys/class/infiniband/mlx5_*; do
                # Ensure it's a directory before proceeding
                if [ -d "$hca_dir" ]; then
                    hca_name=$(basename "$hca_dir")
                    port_state_file="$hca_dir/ports/1/state" # Assume port 1
                    type_file="$hca_dir/ports/1/gid_attrs/types/*"

                    echo "[Infer RoCE] Check if the port state file ${port_state_file} exists and contains 'ACTIVE'"
                    if [ -f "$port_state_file" ] && grep -q "ACTIVE" "$port_state_file" && grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" ${type_file} 2>/dev/null; then
                        echo "[Infer RoCE] Found active HCA: $hca_name"
                        active_hcas+=("$hca_name")
                    else
                        echo "[Infer RoCE] Skipping inactive or down HCA: $hca_name"
                    fi
                fi
            done

            # Check if we found any active HCAs
            if [ ${#active_hcas[@]} -gt 0 ]; then
                # Join the array elements with a comma
                hca_port_pairs=()
                for hca in "${active_hcas[@]}"; do
                  hca_port_pairs+=("${hca}:1")
                done

                active_hca_list=$(IFS=,; echo "${active_hcas[*]}")
                hca_port_pairs_list=$(IFS=,; echo "${hca_port_pairs[*]}")
                echo "[Infer RoCE] Setting active HCAs: ${active_hca_list}"
                export NCCL_IB_HCA=${NCCL_IB_HCA:-${active_hca_list}}
                export NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST:-${hca_port_pairs_list}}
                export UCX_NET_DEVICES=${UCX_NET_DEVICES:-${hca_port_pairs_list}}

                echo "[Infer RoCE] NCCL_IB_HCA=${NCCL_IB_HCA}"
                echo "[Infer RoCE] NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST}"
                echo "[Infer RoCE] UCX_NET_DEVICES=${UCX_NET_DEVICES}"
            else
                echo "[Infer RoCE] WARNING: No active RoCE HCAs found. NCCL_IB_HCA will not be set."
            fi

            if [ ${#active_hcas[@]} -gt 0 ]; then
                echo "[Infer RoCE] Finding GID_INDEX for each active HCA (SR-IOV compatible)..."

                # For SR-IOV environments, find the most common IPv4 RoCE v2 GID index across all HCAs
                declare -A gid_index_count
                declare -A hca_gid_index

                for hca_name in "${active_hcas[@]}"; do
                    echo "[Infer RoCE] Processing HCA: ${hca_name}"

                    # Find all RoCE v2 IPv4 GIDs for this HCA and count by index
                    for tpath in /sys/class/infiniband/${hca_name}/ports/1/gid_attrs/types/*; do
                        if grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" "$tpath" 2>/dev/null; then
                            idx=$(basename "$tpath")
                            gid_file="/sys/class/infiniband/${hca_name}/ports/1/gids/${idx}"
                            # Check for IPv4 GID (contains ffff:)
                            if [ -f "$gid_file" ] && grep -q "ffff:" "$gid_file"; then
                                gid_value=$(cat "$gid_file" 2>/dev/null || echo "")
                                echo "[Infer RoCE] Found IPv4 RoCE v2 GID for ${hca_name}: index=${idx}, gid=${gid_value}"
                                hca_gid_index["${hca_name}"]="${idx}"
                                gid_index_count["${idx}"]=$((${gid_index_count["${idx}"]} + 1))
                                break  # Use first found IPv4 GID per HCA
                            fi
                        fi
                    done
                done

                # Find the most common GID index (most likely to be consistent across nodes)
                best_gid_index=""
                max_count=0
                for idx in "${!gid_index_count[@]}"; do
                    count=${gid_index_count["${idx}"]}
                    echo "[Infer RoCE] GID_INDEX ${idx} found on ${count} HCAs"
                    if [ $count -gt $max_count ]; then
                        max_count=$count
                        best_gid_index="$idx"
                    fi
                done

                # Use deterministic fallback if tied - prefer index 3 (SR-IOV standard)
                if [ ${#gid_index_count[@]} -gt 1 ]; then
                    echo "[Infer RoCE] Multiple GID indices found, selecting most common: ${best_gid_index}"
                    # If there's a tie, prefer index 3 as it's most common in SR-IOV setups
                    if [ -n "${gid_index_count['3']}" ] && [ "${gid_index_count['3']}" -eq "$max_count" ]; then
                        best_gid_index="3"
                        echo "[Infer RoCE] Using deterministic fallback: GID_INDEX=3 (SR-IOV standard)"
                    fi
                fi

                # Check if GID_INDEX is already set via environment variables
                if [ -n "${NCCL_IB_GID_INDEX}" ]; then
                    echo "[Infer RoCE] Using pre-configured NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX} from environment"
                    export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                    export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                    echo "[Infer RoCE] Using pre-configured GID_INDEX=${NCCL_IB_GID_INDEX} for NCCL, NVSHMEM, and UCX"
                elif [ -n "$best_gid_index" ]; then
                    echo "[Infer RoCE] Selected GID_INDEX: ${best_gid_index} (found on ${max_count} HCAs)"

                    export NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX:-$best_gid_index}
                    export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$best_gid_index}
                    export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$best_gid_index}

                    echo "[Infer RoCE] Exported GID_INDEX=${best_gid_index} for NCCL, NVSHMEM, and UCX"
                else
                    echo "[Infer RoCE] ERROR: No valid IPv4 ${KSERVE_INFER_IB_GID_INDEX_GREP} GID_INDEX found on any HCA."
                fi
            else
                echo "[Infer RoCE] No active HCAs found, skipping GID_INDEX inference."
            fi
          fi

          START_RANK=$(( ${LWS_WORKER_INDEX:-0} * {{ or (and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.DataLocal) 1 }} ))

          # --disable-access-log-for-endpoints landed in vLLM 0.16.0 (vllm-project/vllm#30011).
          # Older versions still need the blanket --disable-uvicorn-access-log.
          ACCESS_LOG_ARGS="--disable-uvicorn-access-log"
          VLLM_VERSION=$(vllm --version 2>/dev/null | tail -1 | awk '{print $NF}')
          echo "[access-log-detect] vllm version='${VLLM_VERSION}'"
          if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.16.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.16.0" ]; then
            ACCESS_LOG_ARGS="--disable-access-log-for-endpoints /health,/metrics,/ping"
          fi
          echo "[access-log-detect] selected ACCESS_LOG_ARGS='${ACCESS_LOG_ARGS}'"

          # --shutdown-timeout landed in vLLM 0.18.0 (vllm-project/vllm#36666).
          SHUTDOWN_TIMEOUT_ARGS=""
          if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.18.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.18.0" ]; then
            SHUTDOWN_TIMEOUT_ARGS="--shutdown-timeout {{ if .Spec.Prefill }}{{ shutdownTimeout .Spec.Prefill.Worker 15 }}{{ else }}{{ shutdownTimeout nil 15 }}{{ end }}"
          fi

          # A user-supplied --kv-transfer-config always wins; KServe only fills the flag when it is unset.
          KV_TRANSFER_ARGS=""
          if [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv-transfer-config"* ]] && [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv_transfer_config"* ]] && [[ "$*" != *"--kv-transfer-config"* ]] && [[ "$*" != *"--kv_transfer_config"* ]]; then
            # KSERVE_KV_TRANSFER_ARGS is set as a container env var by the config template;
            # it is empty (no-op) when KV cache offloading is not configured.
            if [ -n "${KSERVE_KV_TRANSFER_ARGS:-}" ]; then
              # --kv-transfer-config with OffloadingConnector requires vLLM 0.22.0+ (vllm-project/vllm#40020).
              if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.22.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.22.0" ]; then
                KV_TRANSFER_ARGS="${KSERVE_KV_TRANSFER_ARGS}"
              fi
            fi
            # This template is only composed for a disaggregated P/D topology (spec.prefill set).
            # Prefill is the KV producer; without a connector here decode has nothing to fetch.
            # Only inject when NIXL is importable. CPU and other non-NIXL engine images
            # raise RuntimeError("NIXL is not available") and never finish starting.
            NIXL_PY=$(command -v python3 || command -v python || true)
            if [ -n "${NIXL_PY}" ] && "${NIXL_PY}" -c "import nixl" >/dev/null 2>&1; then
              if [ -n "${KV_TRANSFER_ARGS}" ]; then
                # Offloading is a tier, not a transport: keep the P/D transfer next to it.
                KV_TRANSFER_FLAG="--kv-transfer-config '"
                OFFLOADING_CONNECTOR="${KV_TRANSFER_ARGS#"${KV_TRANSFER_FLAG}"}"
                KV_TRANSFER_ARGS="${KV_TRANSFER_FLAG}{\"kv_connector\":\"MultiConnector\",\"kv_role\":\"kv_both\",\"kv_connector_extra_config\":{\"connectors\":[{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_producer\"},${OFFLOADING_CONNECTOR%?}]}}'"
                echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_producer) with the OffloadingConnector"
              else
                KV_TRANSFER_ARGS="--kv-transfer-config '{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_producer\"}'"
                echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_producer)"
              fi
            else
              echo "[kv-transfer] NIXL not available, P/D KV transfer stays disabled"
            fi
          fi


          # The vLLM Rust frontend, forced on with VLLM_USE_RUST_FRONTEND (parsed by
          # vLLM as bool(int(value)); any non-zero integer selects it), exits at startup
          # when it receives an argument on its unsupported list instead of ignoring it.
          # --root-path is redundant for these pods: the router's catch-all rule rewrites
          # the /<namespace>/<name> prefix away before requests reach the pod.
          # Python-frontend launches keep the full argument set.
          ROOT_PATH_ARGS="--root-path /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}"
          SSL_REFRESH_ARGS="--enable-ssl-refresh"
          RUST_FRONTEND_ENV="$(printf '%s' "${VLLM_USE_RUST_FRONTEND:-0}" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')"
          # Matched as a decimal integer, never evaluated: $(( )) reads 08 and 09 as
          # octal and fails the launch, while vLLM's int() parse is decimal.
          if [[ "$RUST_FRONTEND_ENV" =~ ^[+-]?[0-9]+$ ]] && [[ ! "$RUST_FRONTEND_ENV" =~ ^[+-]?0+$ ]]; then
            ROOT_PATH_ARGS=""
            echo "[rust-frontend] skipping --root-path: the router rewrites the path prefix before it reaches the pod" >&2
            # The Rust frontend reloads certificates since vLLM 0.36.0 (vllm-project/vllm#47362).
            if [[ ! "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] || [ "$(printf '%s\n%s\n' "0.36.0" "${VLLM_VERSION}" | sort -V | head -1)" != "0.36.0" ]; then
              SSL_REFRESH_ARGS=""
              echo "[rust-frontend] skipping --enable-ssl-refresh: the Rust frontend reloads certificates only since vLLM 0.36.0" >&2
            fi
            # The Rust frontend has no tracing (vllm-project/vllm#44757). The controller adds these
            # flags for spec.tracing when it cannot see the variable: envFrom, valueFrom, image ENV.
            KEPT_ARGS=()
            while [ $# -gt 0 ]; do
              case "$1" in
                --otlp[-_]traces[-_]endpoint*|--collect[-_]detailed[-_]traces*)
                  echo "[rust-frontend] warning: skipping ${1%%=*}: the Rust frontend does not support tracing, so vLLM sends no traces" >&2
                  while [ $# -gt 1 ] && [[ "$2" != -* ]]; do shift; done
                  ;;
                *) KEPT_ARGS+=("$1") ;;
              esac
              shift
            done
            set -- "${KEPT_ARGS[@]}"
          fi

          {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}TLS_CIPHER_ARGS=""
          if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.15.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.15.0" ]; then
            TLS_CIPHER_HELP="$(vllm serve --help=all 2>&1 || true)"
            case "${TLS_CIPHER_HELP}" in
              *--ssl-ciphers*) TLS_CIPHER_ARGS="--ssl-ciphers {{ .GlobalConfig.TLSCipherSuitesOpenSSL }}" ;;
              *) echo "[tls-profile] warning: this vLLM does not support --ssl-ciphers; continuing without the configured cipher policy" >&2 ;;
            esac
          else
            echo "[tls-profile] warning: vLLM ${VLLM_VERSION} is older than 0.15.0 and does not support --ssl-ciphers; continuing without the configured cipher policy" >&2
          fi
          {{ end }}eval "exec vllm serve \
            ${KSERVE_MODEL_ARGS:-/mnt/models} \
            --served-model-name "{{ .Spec.Model.Name }}" "publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name }}" \
            --port 8000 \
            ${ROOT_PATH_ARGS} \
            {{- if and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.Expert }}--enable-expert-parallel{{- end }} \
            {{- if and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.Tensor }}--tensor-parallel-size {{ .Spec.Prefill.Parallelism.Tensor }}{{- end }} \
            --data-parallel-size {{ or (and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.Data) 1 }} \
            --data-parallel-size-local {{ or (and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.DataLocal) 1 }} \
            --data-parallel-address ${DP_ADDRESS} \
            --data-parallel-rpc-port {{ if and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.DataRPCPort }}{{ .Spec.Prefill.Parallelism.DataRPCPort }}{{ else }}5555{{- end }} \
            --data-parallel-start-rank $START_RANK \
            --headless \
            ${ACCESS_LOG_ARGS} \
            ${SHUTDOWN_TIMEOUT_ARGS} \
            ${KV_TRANSFER_ARGS} \
            {{ if .GlobalConfig.EnableTLS }}${SSL_REFRESH_ARGS}{{- end }} \
            {{ if .GlobalConfig.EnableTLS }}--ssl-certfile /var/run/kserve/tls/tls.crt{{- end }} \
            {{ if .GlobalConfig.EnableTLS }}--ssl-keyfile /var/run/kserve/tls/tls.key{{- end }} \
            {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}${TLS_CIPHER_ARGS}{{- end }} \
            ${VLLM_ADDITIONAL_ARGS} \
            \"\$@\""
        - --
        env:
        - name: KSERVE_ARGS_CONFIG_VERSION
          value: "1"
        - name: KSERVE_KV_TRANSFER_ARGS
          value: ""
        - name: KSERVE_MODEL_ARGS
          value: ""
        - name: HOME
          value: /home
        - name: VLLM_LOGGING_LEVEL
          value: INFO
        - name: HF_HUB_CACHE
          value: /models
        - name: VLLM_NIXL_SIDE_CHANNEL_HOST
          valueFrom:
            fieldRef:
              fieldPath: status.podIP
        image: vllm/vllm-openai:v0.34.0
        imagePullPolicy: IfNotPresent
        lifecycle:
          preStop:
            exec:
              command:
              - /bin/sleep
              - "15"
        name: main
        ports:
        - containerPort: 8000
          protocol: TCP
        securityContext:
          allowPrivilegeEscalation: false
          capabilities:
            add:
            - IPC_LOCK
            - SYS_RAWIO
            - NET_RAW
            drop:
            - ALL
          readOnlyRootFilesystem: false
          runAsNonRoot: true
          runAsUser: 2000
          seccompProfile:
            type: RuntimeDefault
        terminationMessagePath: /dev/termination-log
        terminationMessagePolicy: FallbackToLogsOnError
        volumeMounts:
        - mountPath: /home
          name: home
        - mountPath: /tmp
          name: tmp-dir
        - mountPath: /dev/shm
          name: dshm
        - mountPath: /models
          name: model-cache
        - mountPath: /var/run/kserve/tls
          name: tls-certs
          readOnly: true
      terminationGracePeriodSeconds: 60
      volumes:
      - emptyDir: {}
        name: home
      - emptyDir: {}
        name: tmp-dir
      - emptyDir:
          medium: Memory
          sizeLimit: 8Gi
        name: dshm
      - emptyDir: {}
        name: model-cache
      - name: tls-certs
        secret:
          secretName: '{{ ChildName .ObjectMeta.Name `-kserve-self-signed-certs` }}'
---
apiVersion: serving.kserve.io/v1alpha2
kind: LLMInferenceServiceConfig
metadata:
  annotations:
    internal.serving.kserve.io/kv-cache-shm-percent-of-cpu: "120"
    serving.kserve.io/replaces-preset: config-llm-prefill-worker-data-parallel
  name: kserve-config-llm-prefill-worker-data-parallel-multi-port
  namespace: kserve
spec:
  prefill:
    annotations:
      llm-d.ai/active-ports: '{{ activeDataParallelPortsV1 (and .Spec.Prefill .Spec.Prefill.Parallelism)
        }}'
      serving.kserve.io/model-based-routing-enabled: "true"
    labels:
      kserve.io/component: workload
      serving.kserve.io/llmisvc-revision: placeholder
    template:
      containers:
      - command:
        - /bin/bash
        - -c
        - |-
          # In some versions, ZMQ bind doesn't resolve the address through DNS
          # Retry DP_ADDRESS resolution (configurable attempts, default 30)
          RESOLVE_ATTEMPTS=${DP_ADDRESS_RESOLVE_ATTEMPTS:-30}
          for ((i=1; i<=RESOLVE_ATTEMPTS; i++)); do
            DP_ADDRESS=$(getent hosts ${LWS_LEADER_ADDRESS} | cut -d' ' -f1)
            if [ -n "$DP_ADDRESS" ]; then
              echo "DP_ADDRESS=${DP_ADDRESS} (resolved on attempt $i)"
              break
            else
              echo "DP_ADDRESS resolution failed on attempt $i, retrying..."
              sleep 1
            fi
          done

          if [ -z "$DP_ADDRESS" ]; then
            echo "WARNING: Failed to resolve DP_ADDRESS after ${RESOLVE_ATTEMPTS} attempts, falling back to LWS_LEADER_ADDRESS"
            DP_ADDRESS=${LWS_LEADER_ADDRESS}
            echo "DP_ADDRESS=${DP_ADDRESS} (fallback)"
          fi

          if [ "$KSERVE_INFER_ROCE" = "true" ]; then
            echo "Trying to infer RoCE configs ... "
            grep -H . /sys/class/infiniband/*/ports/*/gids/* 2>/dev/null
            grep -H . /sys/class/infiniband/*/ports/*/gid_attrs/types/* 2>/dev/null

            cat /proc/driver/nvidia/params

            KSERVE_INFER_IB_GID_INDEX_GREP=${KSERVE_INFER_IB_GID_INDEX_GREP:-"RoCE v2"}

            echo "[Infer RoCE] Discovering active HCAs ..."
            active_hcas=()
            # Loop through all mlx5 devices found in sysfs
            for hca_dir in /sys/class/infiniband/mlx5_*; do
                # Ensure it's a directory before proceeding
                if [ -d "$hca_dir" ]; then
                    hca_name=$(basename "$hca_dir")
                    port_state_file="$hca_dir/ports/1/state" # Assume port 1
                    type_file="$hca_dir/ports/1/gid_attrs/types/*"

                    echo "[Infer RoCE] Check if the port state file ${port_state_file} exists and contains 'ACTIVE'"
                    if [ -f "$port_state_file" ] && grep -q "ACTIVE" "$port_state_file" && grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" ${type_file} 2>/dev/null; then
                        echo "[Infer RoCE] Found active HCA: $hca_name"
                        active_hcas+=("$hca_name")
                    else
                        echo "[Infer RoCE] Skipping inactive or down HCA: $hca_name"
                    fi
                fi
            done

            # Check if we found any active HCAs
            if [ ${#active_hcas[@]} -gt 0 ]; then
                # Join the array elements with a comma
                hca_port_pairs=()
                for hca in "${active_hcas[@]}"; do
                  hca_port_pairs+=("${hca}:1")
                done

                active_hca_list=$(IFS=,; echo "${active_hcas[*]}")
                hca_port_pairs_list=$(IFS=,; echo "${hca_port_pairs[*]}")
                echo "[Infer RoCE] Setting active HCAs: ${active_hca_list}"
                export NCCL_IB_HCA=${NCCL_IB_HCA:-${active_hca_list}}
                export NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST:-${hca_port_pairs_list}}
                export UCX_NET_DEVICES=${UCX_NET_DEVICES:-${hca_port_pairs_list}}

                echo "[Infer RoCE] NCCL_IB_HCA=${NCCL_IB_HCA}"
                echo "[Infer RoCE] NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST}"
                echo "[Infer RoCE] UCX_NET_DEVICES=${UCX_NET_DEVICES}"
            else
                echo "[Infer RoCE] WARNING: No active RoCE HCAs found. NCCL_IB_HCA will not be set."
            fi

            if [ ${#active_hcas[@]} -gt 0 ]; then
                echo "[Infer RoCE] Finding GID_INDEX for each active HCA (SR-IOV compatible)..."

                # For SR-IOV environments, find the most common IPv4 RoCE v2 GID index across all HCAs
                declare -A gid_index_count
                declare -A hca_gid_index

                for hca_name in "${active_hcas[@]}"; do
                    echo "[Infer RoCE] Processing HCA: ${hca_name}"

                    # Find all RoCE v2 IPv4 GIDs for this HCA and count by index
                    for tpath in /sys/class/infiniband/${hca_name}/ports/1/gid_attrs/types/*; do
                        if grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" "$tpath" 2>/dev/null; then
                            idx=$(basename "$tpath")
                            gid_file="/sys/class/infiniband/${hca_name}/ports/1/gids/${idx}"
                            # Check for IPv4 GID (contains ffff:)
                            if [ -f "$gid_file" ] && grep -q "ffff:" "$gid_file"; then
                                gid_value=$(cat "$gid_file" 2>/dev/null || echo "")
                                echo "[Infer RoCE] Found IPv4 RoCE v2 GID for ${hca_name}: index=${idx}, gid=${gid_value}"
                                hca_gid_index["${hca_name}"]="${idx}"
                                gid_index_count["${idx}"]=$((${gid_index_count["${idx}"]} + 1))
                                break  # Use first found IPv4 GID per HCA
                            fi
                        fi
                    done
                done

                # Find the most common GID index (most likely to be consistent across nodes)
                best_gid_index=""
                max_count=0
                for idx in "${!gid_index_count[@]}"; do
                    count=${gid_index_count["${idx}"]}
                    echo "[Infer RoCE] GID_INDEX ${idx} found on ${count} HCAs"
                    if [ $count -gt $max_count ]; then
                        max_count=$count
                        best_gid_index="$idx"
                    fi
                done

                # Use deterministic fallback if tied - prefer index 3 (SR-IOV standard)
                if [ ${#gid_index_count[@]} -gt 1 ]; then
                    echo "[Infer RoCE] Multiple GID indices found, selecting most common: ${best_gid_index}"
                    # If there's a tie, prefer index 3 as it's most common in SR-IOV setups
                    if [ -n "${gid_index_count['3']}" ] && [ "${gid_index_count['3']}" -eq "$max_count" ]; then
                        best_gid_index="3"
                        echo "[Infer RoCE] Using deterministic fallback: GID_INDEX=3 (SR-IOV standard)"
                    fi
                fi

                # Check if GID_INDEX is already set via environment variables
                if [ -n "${NCCL_IB_GID_INDEX}" ]; then
                    echo "[Infer RoCE] Using pre-configured NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX} from environment"
                    export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                    export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                    echo "[Infer RoCE] Using pre-configured GID_INDEX=${NCCL_IB_GID_INDEX} for NCCL, NVSHMEM, and UCX"
                elif [ -n "$best_gid_index" ]; then
                    echo "[Infer RoCE] Selected GID_INDEX: ${best_gid_index} (found on ${max_count} HCAs)"

                    export NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX:-$best_gid_index}
                    export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$best_gid_index}
                    export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$best_gid_index}

                    echo "[Infer RoCE] Exported GID_INDEX=${best_gid_index} for NCCL, NVSHMEM, and UCX"
                else
                    echo "[Infer RoCE] ERROR: No valid IPv4 ${KSERVE_INFER_IB_GID_INDEX_GREP} GID_INDEX found on any HCA."
                fi
            else
                echo "[Infer RoCE] No active HCAs found, skipping GID_INDEX inference."
            fi
          fi

          START_RANK=0

          # --disable-access-log-for-endpoints landed in vLLM 0.16.0 (vllm-project/vllm#30011).
          # Older versions still need the blanket --disable-uvicorn-access-log.
          ACCESS_LOG_ARGS="--disable-uvicorn-access-log"
          VLLM_VERSION=$(vllm --version 2>/dev/null | tail -1 | awk '{print $NF}')
          echo "[access-log-detect] vllm version='${VLLM_VERSION}'"
          if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.16.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.16.0" ]; then
            ACCESS_LOG_ARGS="--disable-access-log-for-endpoints /health,/metrics,/ping"
          fi
          echo "[access-log-detect] selected ACCESS_LOG_ARGS='${ACCESS_LOG_ARGS}'"

          # --shutdown-timeout landed in vLLM 0.18.0 (vllm-project/vllm#36666).
          SHUTDOWN_TIMEOUT_ARGS=""
          if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.18.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.18.0" ]; then
            SHUTDOWN_TIMEOUT_ARGS="--shutdown-timeout {{ if .Spec.Prefill }}{{ shutdownTimeout .Spec.Prefill.Template 15 }}{{ else }}{{ shutdownTimeout nil 15 }}{{ end }}"
          fi

          # A user-supplied --kv-transfer-config always wins; KServe only fills the flag when it is unset.
          KV_TRANSFER_ARGS=""
          if [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv-transfer-config"* ]] && [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv_transfer_config"* ]] && [[ "$*" != *"--kv-transfer-config"* ]] && [[ "$*" != *"--kv_transfer_config"* ]]; then
            # KSERVE_KV_TRANSFER_ARGS is set as a container env var by the config template;
            # it is empty (no-op) when KV cache offloading is not configured.
            if [ -n "${KSERVE_KV_TRANSFER_ARGS:-}" ]; then
              # --kv-transfer-config with OffloadingConnector requires vLLM 0.22.0+ (vllm-project/vllm#40020).
              if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.22.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.22.0" ]; then
                KV_TRANSFER_ARGS="${KSERVE_KV_TRANSFER_ARGS}"
              fi
            fi
            # This template is only composed for a disaggregated P/D topology (spec.prefill set).
            # Prefill is the KV producer; without a connector here decode has nothing to fetch.
            # Only inject when NIXL is importable. CPU and other non-NIXL engine images
            # raise RuntimeError("NIXL is not available") and never finish starting.
            NIXL_PY=$(command -v python3 || command -v python || true)
            if [ -n "${NIXL_PY}" ] && "${NIXL_PY}" -c "import nixl" >/dev/null 2>&1; then
              if [ -n "${KV_TRANSFER_ARGS}" ]; then
                # Offloading is a tier, not a transport: keep the P/D transfer next to it.
                KV_TRANSFER_FLAG="--kv-transfer-config '"
                OFFLOADING_CONNECTOR="${KV_TRANSFER_ARGS#"${KV_TRANSFER_FLAG}"}"
                KV_TRANSFER_ARGS="${KV_TRANSFER_FLAG}{\"kv_connector\":\"MultiConnector\",\"kv_role\":\"kv_both\",\"kv_connector_extra_config\":{\"connectors\":[{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_producer\"},${OFFLOADING_CONNECTOR%?}]}}'"
                echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_producer) with the OffloadingConnector"
              else
                KV_TRANSFER_ARGS="--kv-transfer-config '{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_producer\"}'"
                echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_producer)"
              fi
            else
              echo "[kv-transfer] NIXL not available, P/D KV transfer stays disabled"
            fi
          fi


          # The vLLM Rust frontend, forced on with VLLM_USE_RUST_FRONTEND (parsed by
          # vLLM as bool(int(value)); any non-zero integer selects it), exits at startup
          # when it receives an argument on its unsupported list instead of ignoring it.
          # --root-path is redundant for these pods: the router's catch-all rule rewrites
          # the /<namespace>/<name> prefix away before requests reach the pod.
          # Python-frontend launches keep the full argument set.
          ROOT_PATH_ARGS="--root-path /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}"
          SSL_REFRESH_ARGS="--enable-ssl-refresh"
          RUST_FRONTEND_ENV="$(printf '%s' "${VLLM_USE_RUST_FRONTEND:-0}" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')"
          # Matched as a decimal integer, never evaluated: $(( )) reads 08 and 09 as
          # octal and fails the launch, while vLLM's int() parse is decimal.
          if [[ "$RUST_FRONTEND_ENV" =~ ^[+-]?[0-9]+$ ]] && [[ ! "$RUST_FRONTEND_ENV" =~ ^[+-]?0+$ ]]; then
            ROOT_PATH_ARGS=""
            echo "[rust-frontend] skipping --root-path: the router rewrites the path prefix before it reaches the pod" >&2
            # The Rust frontend reloads certificates since vLLM 0.36.0 (vllm-project/vllm#47362).
            if [[ ! "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] || [ "$(printf '%s\n%s\n' "0.36.0" "${VLLM_VERSION}" | sort -V | head -1)" != "0.36.0" ]; then
              SSL_REFRESH_ARGS=""
              echo "[rust-frontend] skipping --enable-ssl-refresh: the Rust frontend reloads certificates only since vLLM 0.36.0" >&2
            fi
            # The Rust frontend has no tracing (vllm-project/vllm#44757). The controller adds these
            # flags for spec.tracing when it cannot see the variable: envFrom, valueFrom, image ENV.
            KEPT_ARGS=()
            while [ $# -gt 0 ]; do
              case "$1" in
                --otlp[-_]traces[-_]endpoint*|--collect[-_]detailed[-_]traces*)
                  echo "[rust-frontend] warning: skipping ${1%%=*}: the Rust frontend does not support tracing, so vLLM sends no traces" >&2
                  while [ $# -gt 1 ] && [[ "$2" != -* ]]; do shift; done
                  ;;
                *) KEPT_ARGS+=("$1") ;;
              esac
              shift
            done
            set -- "${KEPT_ARGS[@]}"
          fi

          eval "exec vllm serve \
            ${KSERVE_MODEL_ARGS:-/mnt/models} \
            --served-model-name "{{ .Spec.Model.Name }}" "publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name }}" \
            --port 8000 \
            ${ROOT_PATH_ARGS} \
            {{- if and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.Expert -}}--enable-expert-parallel{{- end }} \
            {{- if and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.Tensor -}}--tensor-parallel-size {{ .Spec.Prefill.Parallelism.Tensor }}{{- end }} \
            --data-parallel-size {{ or (and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.Data) 1 }} \
            --data-parallel-size-local {{ or (and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.DataLocal) 1 }} \
            --data-parallel-address ${DP_ADDRESS} \
            --data-parallel-rpc-port {{ if and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.DataRPCPort }}{{ .Spec.Prefill.Parallelism.DataRPCPort }}{{ else }}5555{{- end }} \
            {{ if gt (localDataParallelRanksV1 (and .Spec.Prefill .Spec.Prefill.Parallelism)) 1 }}--data-parallel-multi-port-external-lb --data-parallel-supervisor-port=8008 --data-parallel-start-rank $START_RANK{{ else }}--data-parallel-rank $START_RANK{{ end }} \
            ${ACCESS_LOG_ARGS} \
            ${SHUTDOWN_TIMEOUT_ARGS} \
            ${KV_TRANSFER_ARGS} \
            {{ if .GlobalConfig.EnableTLS }}${SSL_REFRESH_ARGS}{{- end }} \
            {{ if .GlobalConfig.EnableTLS }}--ssl-certfile /var/run/kserve/tls/tls.crt{{- end }} \
            {{ if .GlobalConfig.EnableTLS }}--ssl-keyfile /var/run/kserve/tls/tls.key{{- end }} \
            ${VLLM_ADDITIONAL_ARGS} \
            \"\$@\""
        - --
        env:
        - name: KSERVE_ARGS_CONFIG_VERSION
          value: "1"
        - name: KSERVE_KV_TRANSFER_ARGS
          value: ""
        - name: KSERVE_MODEL_ARGS
          value: ""
        - name: HOME
          value: /home
        - name: VLLM_LOGGING_LEVEL
          value: INFO
        - name: HF_HUB_CACHE
          value: /models
        - name: VLLM_NIXL_SIDE_CHANNEL_HOST
          valueFrom:
            fieldRef:
              fieldPath: status.podIP
        - name: VLLM_ENGINE_READY_TIMEOUT_S
          value: "3000"
        - name: VLLM_RANDOMIZE_DP_DUMMY_INPUTS
          value: "1"
        - name: VLLM_SKIP_P2P_CHECK
          value: "1"
        - name: NVIDIA_GDRCOPY
          value: enabled
        - name: GLOO_SOCKET_IFNAME
          value: eth0
        - name: NCCL_SOCKET_IFNAME
          value: eth0
        - name: VLLM_HTTP_TIMEOUT_KEEP_ALIVE
          value: "120"
        - name: CUDA_CACHE_PATH
          value: /var/cache/vllm/cuda
        - name: CCACHE_DIR
          value: /var/cache/vllm/ccache
        - name: VLLM_CACHE_ROOT
          value: /var/cache/vllm/vllm
        - name: FLASHINFER_WORKSPACE_BASE
          value: /var/cache/vllm/flashinfer
        image: vllm/vllm-openai:v0.34.0
        imagePullPolicy: IfNotPresent
        lifecycle:
          preStop:
            exec:
              command:
              - /bin/sleep
              - "15"
        livenessProbe:
          failureThreshold: 10
          httpGet:
            path: /health
            port: '{{ if gt (localDataParallelRanksV1 (and .Spec.Prefill .Spec.Prefill.Parallelism))
              1 }}dp-supervisor{{ else }}dp-rank-0{{ end }}'
            scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
          periodSeconds: 10
          timeoutSeconds: 1
        name: main
        ports:
        - containerPort: 8008
          name: dp-supervisor
          protocol: TCP
        - containerPort: 8000
          name: dp-rank-0
          protocol: TCP
        - containerPort: 8001
          name: dp-rank-1
          protocol: TCP
        - containerPort: 8002
          name: dp-rank-2
          protocol: TCP
        - containerPort: 8003
          name: dp-rank-3
          protocol: TCP
        - containerPort: 8004
          name: dp-rank-4
          protocol: TCP
        - containerPort: 8005
          name: dp-rank-5
          protocol: TCP
        - containerPort: 8006
          name: dp-rank-6
          protocol: TCP
        - containerPort: 8007
          name: dp-rank-7
          protocol: TCP
        readinessProbe:
          failureThreshold: 2
          httpGet:
            path: '{{ if gt (localDataParallelRanksV1 (and .Spec.Prefill .Spec.Prefill.Parallelism))
              1 }}/readyz{{ else }}/health{{ end }}'
            port: '{{ if gt (localDataParallelRanksV1 (and .Spec.Prefill .Spec.Prefill.Parallelism))
              1 }}dp-supervisor{{ else }}dp-rank-0{{ end }}'
            scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
          periodSeconds: 1
          timeoutSeconds: 1
        securityContext:
          allowPrivilegeEscalation: false
          capabilities:
            add:
            - IPC_LOCK
            - SYS_RAWIO
            - NET_RAW
            drop:
            - ALL
          readOnlyRootFilesystem: false
          runAsNonRoot: true
          runAsUser: 2000
          seccompProfile:
            type: RuntimeDefault
        startupProbe:
          failureThreshold: 60
          httpGet:
            path: /health
            port: '{{ if gt (localDataParallelRanksV1 (and .Spec.Prefill .Spec.Prefill.Parallelism))
              1 }}dp-supervisor{{ else }}dp-rank-0{{ end }}'
            scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
          periodSeconds: 10
        terminationMessagePath: /dev/termination-log
        terminationMessagePolicy: FallbackToLogsOnError
        volumeMounts:
        - mountPath: /home
          name: home
        - mountPath: /tmp
          name: tmp-dir
        - mountPath: /var/cache/vllm
          name: jit-cache
        - mountPath: /dev/shm
          name: dshm
        - mountPath: /models
          name: model-cache
        - mountPath: /var/run/kserve/tls
          name: tls-certs
          readOnly: true
      terminationGracePeriodSeconds: 60
      volumes:
      - emptyDir: {}
        name: home
      - emptyDir: {}
        name: tmp-dir
      - emptyDir: {}
        name: jit-cache
      - emptyDir:
          medium: Memory
          sizeLimit: 8Gi
        name: dshm
      - emptyDir: {}
        name: model-cache
      - name: tls-certs
        secret:
          secretName: '{{ ChildName .ObjectMeta.Name `-kserve-self-signed-certs` }}'
    worker:
      containers:
      - command:
        - /bin/bash
        - -c
        - |-
          # In some versions, ZMQ bind doesn't resolve the address through DNS
          # Retry DP_ADDRESS resolution (configurable attempts, default 30)
          RESOLVE_ATTEMPTS=${DP_ADDRESS_RESOLVE_ATTEMPTS:-30}
          for ((i=1; i<=RESOLVE_ATTEMPTS; i++)); do
            DP_ADDRESS=$(getent hosts ${LWS_LEADER_ADDRESS} | cut -d' ' -f1)
            if [ -n "$DP_ADDRESS" ]; then
              echo "DP_ADDRESS=${DP_ADDRESS} (resolved on attempt $i)"
              break
            else
              echo "DP_ADDRESS resolution failed on attempt $i, retrying..."
              sleep 1
            fi
          done

          if [ -z "$DP_ADDRESS" ]; then
            echo "WARNING: Failed to resolve DP_ADDRESS after ${RESOLVE_ATTEMPTS} attempts, falling back to LWS_LEADER_ADDRESS"
            DP_ADDRESS=${LWS_LEADER_ADDRESS}
            echo "DP_ADDRESS=${DP_ADDRESS} (fallback)"
          fi

          if [ "$KSERVE_INFER_ROCE" = "true" ]; then
            echo "Trying to infer RoCE configs ... "
            grep -H . /sys/class/infiniband/*/ports/*/gids/* 2>/dev/null
            grep -H . /sys/class/infiniband/*/ports/*/gid_attrs/types/* 2>/dev/null

            cat /proc/driver/nvidia/params

            KSERVE_INFER_IB_GID_INDEX_GREP=${KSERVE_INFER_IB_GID_INDEX_GREP:-"RoCE v2"}

            echo "[Infer RoCE] Discovering active HCAs ..."
            active_hcas=()
            # Loop through all mlx5 devices found in sysfs
            for hca_dir in /sys/class/infiniband/mlx5_*; do
                # Ensure it's a directory before proceeding
                if [ -d "$hca_dir" ]; then
                    hca_name=$(basename "$hca_dir")
                    port_state_file="$hca_dir/ports/1/state" # Assume port 1
                    type_file="$hca_dir/ports/1/gid_attrs/types/*"

                    echo "[Infer RoCE] Check if the port state file ${port_state_file} exists and contains 'ACTIVE'"
                    if [ -f "$port_state_file" ] && grep -q "ACTIVE" "$port_state_file" && grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" ${type_file} 2>/dev/null; then
                        echo "[Infer RoCE] Found active HCA: $hca_name"
                        active_hcas+=("$hca_name")
                    else
                        echo "[Infer RoCE] Skipping inactive or down HCA: $hca_name"
                    fi
                fi
            done

            # Check if we found any active HCAs
            if [ ${#active_hcas[@]} -gt 0 ]; then
                # Join the array elements with a comma
                hca_port_pairs=()
                for hca in "${active_hcas[@]}"; do
                  hca_port_pairs+=("${hca}:1")
                done

                active_hca_list=$(IFS=,; echo "${active_hcas[*]}")
                hca_port_pairs_list=$(IFS=,; echo "${hca_port_pairs[*]}")
                echo "[Infer RoCE] Setting active HCAs: ${active_hca_list}"
                export NCCL_IB_HCA=${NCCL_IB_HCA:-${active_hca_list}}
                export NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST:-${hca_port_pairs_list}}
                export UCX_NET_DEVICES=${UCX_NET_DEVICES:-${hca_port_pairs_list}}

                echo "[Infer RoCE] NCCL_IB_HCA=${NCCL_IB_HCA}"
                echo "[Infer RoCE] NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST}"
                echo "[Infer RoCE] UCX_NET_DEVICES=${UCX_NET_DEVICES}"
            else
                echo "[Infer RoCE] WARNING: No active RoCE HCAs found. NCCL_IB_HCA will not be set."
            fi

            if [ ${#active_hcas[@]} -gt 0 ]; then
                echo "[Infer RoCE] Finding GID_INDEX for each active HCA (SR-IOV compatible)..."

                # For SR-IOV environments, find the most common IPv4 RoCE v2 GID index across all HCAs
                declare -A gid_index_count
                declare -A hca_gid_index

                for hca_name in "${active_hcas[@]}"; do
                    echo "[Infer RoCE] Processing HCA: ${hca_name}"

                    # Find all RoCE v2 IPv4 GIDs for this HCA and count by index
                    for tpath in /sys/class/infiniband/${hca_name}/ports/1/gid_attrs/types/*; do
                        if grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" "$tpath" 2>/dev/null; then
                            idx=$(basename "$tpath")
                            gid_file="/sys/class/infiniband/${hca_name}/ports/1/gids/${idx}"
                            # Check for IPv4 GID (contains ffff:)
                            if [ -f "$gid_file" ] && grep -q "ffff:" "$gid_file"; then
                                gid_value=$(cat "$gid_file" 2>/dev/null || echo "")
                                echo "[Infer RoCE] Found IPv4 RoCE v2 GID for ${hca_name}: index=${idx}, gid=${gid_value}"
                                hca_gid_index["${hca_name}"]="${idx}"
                                gid_index_count["${idx}"]=$((${gid_index_count["${idx}"]} + 1))
                                break  # Use first found IPv4 GID per HCA
                            fi
                        fi
                    done
                done

                # Find the most common GID index (most likely to be consistent across nodes)
                best_gid_index=""
                max_count=0
                for idx in "${!gid_index_count[@]}"; do
                    count=${gid_index_count["${idx}"]}
                    echo "[Infer RoCE] GID_INDEX ${idx} found on ${count} HCAs"
                    if [ $count -gt $max_count ]; then
                        max_count=$count
                        best_gid_index="$idx"
                    fi
                done

                # Use deterministic fallback if tied - prefer index 3 (SR-IOV standard)
                if [ ${#gid_index_count[@]} -gt 1 ]; then
                    echo "[Infer RoCE] Multiple GID indices found, selecting most common: ${best_gid_index}"
                    # If there's a tie, prefer index 3 as it's most common in SR-IOV setups
                    if [ -n "${gid_index_count['3']}" ] && [ "${gid_index_count['3']}" -eq "$max_count" ]; then
                        best_gid_index="3"
                        echo "[Infer RoCE] Using deterministic fallback: GID_INDEX=3 (SR-IOV standard)"
                    fi
                fi

                # Check if GID_INDEX is already set via environment variables
                if [ -n "${NCCL_IB_GID_INDEX}" ]; then
                    echo "[Infer RoCE] Using pre-configured NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX} from environment"
                    export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                    export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                    echo "[Infer RoCE] Using pre-configured GID_INDEX=${NCCL_IB_GID_INDEX} for NCCL, NVSHMEM, and UCX"
                elif [ -n "$best_gid_index" ]; then
                    echo "[Infer RoCE] Selected GID_INDEX: ${best_gid_index} (found on ${max_count} HCAs)"

                    export NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX:-$best_gid_index}
                    export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$best_gid_index}
                    export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$best_gid_index}

                    echo "[Infer RoCE] Exported GID_INDEX=${best_gid_index} for NCCL, NVSHMEM, and UCX"
                else
                    echo "[Infer RoCE] ERROR: No valid IPv4 ${KSERVE_INFER_IB_GID_INDEX_GREP} GID_INDEX found on any HCA."
                fi
            else
                echo "[Infer RoCE] No active HCAs found, skipping GID_INDEX inference."
            fi
          fi

          START_RANK=$(( ${LWS_WORKER_INDEX:-0} * {{ or (and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.DataLocal) 1 }} ))

          # --disable-access-log-for-endpoints landed in vLLM 0.16.0 (vllm-project/vllm#30011).
          # Older versions still need the blanket --disable-uvicorn-access-log.
          ACCESS_LOG_ARGS="--disable-uvicorn-access-log"
          VLLM_VERSION=$(vllm --version 2>/dev/null | tail -1 | awk '{print $NF}')
          echo "[access-log-detect] vllm version='${VLLM_VERSION}'"
          if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.16.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.16.0" ]; then
            ACCESS_LOG_ARGS="--disable-access-log-for-endpoints /health,/metrics,/ping"
          fi
          echo "[access-log-detect] selected ACCESS_LOG_ARGS='${ACCESS_LOG_ARGS}'"

          # --shutdown-timeout landed in vLLM 0.18.0 (vllm-project/vllm#36666).
          SHUTDOWN_TIMEOUT_ARGS=""
          if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.18.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.18.0" ]; then
            SHUTDOWN_TIMEOUT_ARGS="--shutdown-timeout {{ if .Spec.Prefill }}{{ shutdownTimeout .Spec.Prefill.Worker 15 }}{{ else }}{{ shutdownTimeout nil 15 }}{{ end }}"
          fi

          # A user-supplied --kv-transfer-config always wins; KServe only fills the flag when it is unset.
          KV_TRANSFER_ARGS=""
          if [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv-transfer-config"* ]] && [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv_transfer_config"* ]] && [[ "$*" != *"--kv-transfer-config"* ]] && [[ "$*" != *"--kv_transfer_config"* ]]; then
            # KSERVE_KV_TRANSFER_ARGS is set as a container env var by the config template;
            # it is empty (no-op) when KV cache offloading is not configured.
            if [ -n "${KSERVE_KV_TRANSFER_ARGS:-}" ]; then
              # --kv-transfer-config with OffloadingConnector requires vLLM 0.22.0+ (vllm-project/vllm#40020).
              if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.22.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.22.0" ]; then
                KV_TRANSFER_ARGS="${KSERVE_KV_TRANSFER_ARGS}"
              fi
            fi
            # This template is only composed for a disaggregated P/D topology (spec.prefill set).
            # Prefill is the KV producer; without a connector here decode has nothing to fetch.
            # Only inject when NIXL is importable. CPU and other non-NIXL engine images
            # raise RuntimeError("NIXL is not available") and never finish starting.
            NIXL_PY=$(command -v python3 || command -v python || true)
            if [ -n "${NIXL_PY}" ] && "${NIXL_PY}" -c "import nixl" >/dev/null 2>&1; then
              if [ -n "${KV_TRANSFER_ARGS}" ]; then
                # Offloading is a tier, not a transport: keep the P/D transfer next to it.
                KV_TRANSFER_FLAG="--kv-transfer-config '"
                OFFLOADING_CONNECTOR="${KV_TRANSFER_ARGS#"${KV_TRANSFER_FLAG}"}"
                KV_TRANSFER_ARGS="${KV_TRANSFER_FLAG}{\"kv_connector\":\"MultiConnector\",\"kv_role\":\"kv_both\",\"kv_connector_extra_config\":{\"connectors\":[{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_producer\"},${OFFLOADING_CONNECTOR%?}]}}'"
                echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_producer) with the OffloadingConnector"
              else
                KV_TRANSFER_ARGS="--kv-transfer-config '{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_producer\"}'"
                echo "[kv-transfer] NIXL available, enabling NixlConnector (kv_producer)"
              fi
            else
              echo "[kv-transfer] NIXL not available, P/D KV transfer stays disabled"
            fi
          fi


          # The vLLM Rust frontend, forced on with VLLM_USE_RUST_FRONTEND (parsed by
          # vLLM as bool(int(value)); any non-zero integer selects it), exits at startup
          # when it receives an argument on its unsupported list instead of ignoring it.
          # --root-path is redundant for these pods: the router's catch-all rule rewrites
          # the /<namespace>/<name> prefix away before requests reach the pod.
          # Python-frontend launches keep the full argument set.
          ROOT_PATH_ARGS="--root-path /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}"
          SSL_REFRESH_ARGS="--enable-ssl-refresh"
          RUST_FRONTEND_ENV="$(printf '%s' "${VLLM_USE_RUST_FRONTEND:-0}" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')"
          # Matched as a decimal integer, never evaluated: $(( )) reads 08 and 09 as
          # octal and fails the launch, while vLLM's int() parse is decimal.
          if [[ "$RUST_FRONTEND_ENV" =~ ^[+-]?[0-9]+$ ]] && [[ ! "$RUST_FRONTEND_ENV" =~ ^[+-]?0+$ ]]; then
            ROOT_PATH_ARGS=""
            echo "[rust-frontend] skipping --root-path: the router rewrites the path prefix before it reaches the pod" >&2
            # The Rust frontend reloads certificates since vLLM 0.36.0 (vllm-project/vllm#47362).
            if [[ ! "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] || [ "$(printf '%s\n%s\n' "0.36.0" "${VLLM_VERSION}" | sort -V | head -1)" != "0.36.0" ]; then
              SSL_REFRESH_ARGS=""
              echo "[rust-frontend] skipping --enable-ssl-refresh: the Rust frontend reloads certificates only since vLLM 0.36.0" >&2
            fi
            # The Rust frontend has no tracing (vllm-project/vllm#44757). The controller adds these
            # flags for spec.tracing when it cannot see the variable: envFrom, valueFrom, image ENV.
            KEPT_ARGS=()
            while [ $# -gt 0 ]; do
              case "$1" in
                --otlp[-_]traces[-_]endpoint*|--collect[-_]detailed[-_]traces*)
                  echo "[rust-frontend] warning: skipping ${1%%=*}: the Rust frontend does not support tracing, so vLLM sends no traces" >&2
                  while [ $# -gt 1 ] && [[ "$2" != -* ]]; do shift; done
                  ;;
                *) KEPT_ARGS+=("$1") ;;
              esac
              shift
            done
            set -- "${KEPT_ARGS[@]}"
          fi

          eval "exec vllm serve \
            ${KSERVE_MODEL_ARGS:-/mnt/models} \
            --served-model-name "{{ .Spec.Model.Name }}" "publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name }}" \
            --port 8000 \
            ${ROOT_PATH_ARGS} \
            {{- if and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.Expert }}--enable-expert-parallel{{- end }} \
            {{- if and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.Tensor }}--tensor-parallel-size {{ .Spec.Prefill.Parallelism.Tensor }}{{- end }} \
            --data-parallel-size {{ or (and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.Data) 1 }} \
            --data-parallel-size-local {{ or (and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.DataLocal) 1 }} \
            --data-parallel-address ${DP_ADDRESS} \
            --data-parallel-rpc-port {{ if and .Spec.Prefill .Spec.Prefill.Parallelism .Spec.Prefill.Parallelism.DataRPCPort }}{{ .Spec.Prefill.Parallelism.DataRPCPort }}{{ else }}5555{{- end }} \
            {{ if gt (localDataParallelRanksV1 (and .Spec.Prefill .Spec.Prefill.Parallelism)) 1 }}--data-parallel-multi-port-external-lb --data-parallel-supervisor-port=8008 --data-parallel-start-rank $START_RANK{{ else }}--data-parallel-rank $START_RANK{{ end }} \
            ${ACCESS_LOG_ARGS} \
            ${SHUTDOWN_TIMEOUT_ARGS} \
            ${KV_TRANSFER_ARGS} \
            {{ if .GlobalConfig.EnableTLS }}${SSL_REFRESH_ARGS}{{- end }} \
            {{ if .GlobalConfig.EnableTLS }}--ssl-certfile /var/run/kserve/tls/tls.crt{{- end }} \
            {{ if .GlobalConfig.EnableTLS }}--ssl-keyfile /var/run/kserve/tls/tls.key{{- end }} \
            ${VLLM_ADDITIONAL_ARGS} \
            \"\$@\""
        - --
        env:
        - name: KSERVE_ARGS_CONFIG_VERSION
          value: "1"
        - name: KSERVE_KV_TRANSFER_ARGS
          value: ""
        - name: KSERVE_MODEL_ARGS
          value: ""
        - name: HOME
          value: /home
        - name: VLLM_LOGGING_LEVEL
          value: INFO
        - name: HF_HUB_CACHE
          value: /models
        - name: VLLM_NIXL_SIDE_CHANNEL_HOST
          valueFrom:
            fieldRef:
              fieldPath: status.podIP
        - name: VLLM_ENGINE_READY_TIMEOUT_S
          value: "3000"
        - name: VLLM_RANDOMIZE_DP_DUMMY_INPUTS
          value: "1"
        - name: VLLM_SKIP_P2P_CHECK
          value: "1"
        - name: NVIDIA_GDRCOPY
          value: enabled
        - name: GLOO_SOCKET_IFNAME
          value: eth0
        - name: NCCL_SOCKET_IFNAME
          value: eth0
        - name: VLLM_HTTP_TIMEOUT_KEEP_ALIVE
          value: "120"
        - name: CUDA_CACHE_PATH
          value: /var/cache/vllm/cuda
        - name: CCACHE_DIR
          value: /var/cache/vllm/ccache
        - name: VLLM_CACHE_ROOT
          value: /var/cache/vllm/vllm
        - name: FLASHINFER_WORKSPACE_BASE
          value: /var/cache/vllm/flashinfer
        image: vllm/vllm-openai:v0.34.0
        imagePullPolicy: IfNotPresent
        lifecycle:
          preStop:
            exec:
              command:
              - /bin/sleep
              - "15"
        livenessProbe:
          failureThreshold: 10
          httpGet:
            path: /health
            port: '{{ if gt (localDataParallelRanksV1 (and .Spec.Prefill .Spec.Prefill.Parallelism))
              1 }}dp-supervisor{{ else }}dp-rank-0{{ end }}'
            scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
          periodSeconds: 10
          timeoutSeconds: 1
        name: main
        ports:
        - containerPort: 8008
          name: dp-supervisor
          protocol: TCP
        - containerPort: 8000
          name: dp-rank-0
          protocol: TCP
        - containerPort: 8001
          name: dp-rank-1
          protocol: TCP
        - containerPort: 8002
          name: dp-rank-2
          protocol: TCP
        - containerPort: 8003
          name: dp-rank-3
          protocol: TCP
        - containerPort: 8004
          name: dp-rank-4
          protocol: TCP
        - containerPort: 8005
          name: dp-rank-5
          protocol: TCP
        - containerPort: 8006
          name: dp-rank-6
          protocol: TCP
        - containerPort: 8007
          name: dp-rank-7
          protocol: TCP
        readinessProbe:
          failureThreshold: 2
          httpGet:
            path: '{{ if gt (localDataParallelRanksV1 (and .Spec.Prefill .Spec.Prefill.Parallelism))
              1 }}/readyz{{ else }}/health{{ end }}'
            port: '{{ if gt (localDataParallelRanksV1 (and .Spec.Prefill .Spec.Prefill.Parallelism))
              1 }}dp-supervisor{{ else }}dp-rank-0{{ end }}'
            scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
          periodSeconds: 1
          timeoutSeconds: 1
        securityContext:
          allowPrivilegeEscalation: false
          capabilities:
            add:
            - IPC_LOCK
            - SYS_RAWIO
            - NET_RAW
            drop:
            - ALL
          readOnlyRootFilesystem: false
          runAsNonRoot: true
          runAsUser: 2000
          seccompProfile:
            type: RuntimeDefault
        startupProbe:
          failureThreshold: 60
          httpGet:
            path: /health
            port: '{{ if gt (localDataParallelRanksV1 (and .Spec.Prefill .Spec.Prefill.Parallelism))
              1 }}dp-supervisor{{ else }}dp-rank-0{{ end }}'
            scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
          periodSeconds: 10
        terminationMessagePath: /dev/termination-log
        terminationMessagePolicy: FallbackToLogsOnError
        volumeMounts:
        - mountPath: /home
          name: home
        - mountPath: /tmp
          name: tmp-dir
        - mountPath: /var/cache/vllm
          name: jit-cache
        - mountPath: /dev/shm
          name: dshm
        - mountPath: /models
          name: model-cache
        - mountPath: /var/run/kserve/tls
          name: tls-certs
          readOnly: true
      terminationGracePeriodSeconds: 60
      volumes:
      - emptyDir: {}
        name: home
      - emptyDir: {}
        name: tmp-dir
      - emptyDir: {}
        name: jit-cache
      - emptyDir:
          medium: Memory
          sizeLimit: 8Gi
        name: dshm
      - emptyDir: {}
        name: model-cache
      - name: tls-certs
        secret:
          secretName: '{{ ChildName .ObjectMeta.Name `-kserve-self-signed-certs` }}'
---
apiVersion: serving.kserve.io/v1alpha2
kind: LLMInferenceServiceConfig
metadata:
  name: kserve-config-llm-router-route
  namespace: kserve
spec:
  router:
    route:
      http:
        spec:
          parentRefs:
          - group: gateway.networking.k8s.io
            kind: Gateway
            name: '{{ .GlobalConfig.IngressGatewayName }}'
            namespace: '{{ .GlobalConfig.IngressGatewayNamespace }}'
          rules:
          - backendRefs:
            - group: inference.networking.k8s.io
              kind: InferencePool
              name: '{{ ChildName .ObjectMeta.Name `-inference-pool` }}'
              port: 8000
              weight: 1
            filters:
            - type: URLRewrite
              urlRewrite:
                path:
                  replacePrefixMatch: /v1/completions
                  type: ReplacePrefixMatch
            matches:
            - path:
                type: PathPrefix
                value: /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}/v1/completions
            name: v1-completions-path
            timeouts:
              backendRequest: 0s
              request: 0s
          - backendRefs:
            - group: inference.networking.k8s.io
              kind: InferencePool
              name: '{{ ChildName .ObjectMeta.Name `-inference-pool` }}'
              port: 8000
              weight: 1
            filters:
            - type: URLRewrite
              urlRewrite:
                path:
                  replacePrefixMatch: /v1/chat/completions
                  type: ReplacePrefixMatch
            matches:
            - path:
                type: PathPrefix
                value: /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}/v1/chat/completions
            name: v1-chat-completions-path
            timeouts:
              backendRequest: 0s
              request: 0s
          - backendRefs:
            - group: inference.networking.k8s.io
              kind: InferencePool
              name: '{{ ChildName .ObjectMeta.Name `-inference-pool` }}'
              port: 8000
              weight: 1
            filters:
            - type: URLRewrite
              urlRewrite:
                path:
                  replacePrefixMatch: /v1/responses
                  type: ReplacePrefixMatch
            matches:
            - path:
                type: PathPrefix
                value: /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}/v1/responses
            name: v1-responses-path
            timeouts:
              backendRequest: 0s
              request: 0s
          - backendRefs:
            - group: inference.networking.k8s.io
              kind: InferencePool
              name: '{{ ChildName .ObjectMeta.Name `-inference-pool` }}'
              port: 8000
              weight: 1
            filters:
            - type: URLRewrite
              urlRewrite:
                path:
                  replacePrefixMatch: /v1/messages
                  type: ReplacePrefixMatch
            matches:
            - path:
                type: PathPrefix
                value: /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}/v1/messages
            name: v1-messages-path
            timeouts:
              backendRequest: 0s
              request: 0s
          - backendRefs:
            - group: inference.networking.k8s.io
              kind: InferencePool
              name: '{{ ChildName .ObjectMeta.Name `-inference-pool` }}'
              port: 8000
              weight: 1
            filters:
            - type: URLRewrite
              urlRewrite:
                path:
                  replacePrefixMatch: /v1/audio
                  type: ReplacePrefixMatch
            matches:
            - path:
                type: PathPrefix
                value: /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}/v1/audio
            name: v1-audio-path
            timeouts:
              backendRequest: 0s
              request: 600s
          - backendRefs:
            - group: inference.networking.k8s.io
              kind: InferencePool
              name: '{{ ChildName .ObjectMeta.Name `-inference-pool` }}'
              port: 8000
              weight: 1
            filters:
            - type: URLRewrite
              urlRewrite:
                path:
                  replacePrefixMatch: /v1/images
                  type: ReplacePrefixMatch
            matches:
            - path:
                type: PathPrefix
                value: /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}/v1/images
            name: v1-images-path
            timeouts:
              backendRequest: 0s
              request: 600s
          - backendRefs:
            - group: inference.networking.k8s.io
              kind: InferencePool
              name: '{{ ChildName .ObjectMeta.Name `-inference-pool` }}'
              port: 8000
              weight: 1
            matches:
            - headers:
              - name: '{{ .GlobalConfig.ModelBasedRoutingHeaderName }}'
                type: Exact
                value: publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}
              path:
                type: Exact
                value: /v1/completions
            - headers:
              - name: '{{ .GlobalConfig.ModelBasedRoutingHeaderName }}'
                type: Exact
                value: publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}
              path:
                type: Exact
                value: /v1/completions/
            - headers:
              - name: '{{ .GlobalConfig.ModelBasedRoutingHeaderName }}'
                type: Exact
                value: publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}
              path:
                type: Exact
                value: /v1/chat/completions
            - headers:
              - name: '{{ .GlobalConfig.ModelBasedRoutingHeaderName }}'
                type: Exact
                value: publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}
              path:
                type: Exact
                value: /v1/chat/completions/
            - headers:
              - name: '{{ .GlobalConfig.ModelBasedRoutingHeaderName }}'
                type: Exact
                value: publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}
              path:
                type: Exact
                value: /v1/responses
            - headers:
              - name: '{{ .GlobalConfig.ModelBasedRoutingHeaderName }}'
                type: Exact
                value: publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}
              path:
                type: Exact
                value: /v1/responses/
            - headers:
              - name: '{{ .GlobalConfig.ModelBasedRoutingHeaderName }}'
                type: Exact
                value: publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}
              path:
                type: Exact
                value: /v1/messages
            - headers:
              - name: '{{ .GlobalConfig.ModelBasedRoutingHeaderName }}'
                type: Exact
                value: publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}
              path:
                type: Exact
                value: /v1/messages/
            - headers:
              - name: '{{ .GlobalConfig.ModelBasedRoutingHeaderName }}'
                type: Exact
                value: publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}
              path:
                type: Exact
                value: /v1/audio/speech
            - headers:
              - name: '{{ .GlobalConfig.ModelBasedRoutingHeaderName }}'
                type: Exact
                value: publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}
              path:
                type: Exact
                value: /v1/audio/speech/
            - headers:
              - name: '{{ .GlobalConfig.ModelBasedRoutingHeaderName }}'
                type: Exact
                value: publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}
              path:
                type: Exact
                value: /v1/audio/transcriptions
            - headers:
              - name: '{{ .GlobalConfig.ModelBasedRoutingHeaderName }}'
                type: Exact
                value: publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}
              path:
                type: Exact
                value: /v1/audio/transcriptions/
            - headers:
              - name: '{{ .GlobalConfig.ModelBasedRoutingHeaderName }}'
                type: Exact
                value: publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}
              path:
                type: Exact
                value: /v1/images/generations
            - headers:
              - name: '{{ .GlobalConfig.ModelBasedRoutingHeaderName }}'
                type: Exact
                value: publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}
              path:
                type: Exact
                value: /v1/images/generations/
            name: v1-model-routing
            timeouts:
              backendRequest: 0s
              request: 0s
          - backendRefs:
            - group: inference.networking.k8s.io
              kind: InferencePool
              name: '{{ ChildName .ObjectMeta.Name `-inference-pool` }}'
              port: 8000
              weight: 1
            filters:
            - type: URLRewrite
              urlRewrite:
                path:
                  replacePrefixMatch: /v1/completions
                  type: ReplacePrefixMatch
            matches:
            - path:
                type: PathPrefix
                value: /publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}/v1/completions
            name: v1-completions-publisher-path
            timeouts:
              backendRequest: 0s
              request: 0s
          - backendRefs:
            - group: inference.networking.k8s.io
              kind: InferencePool
              name: '{{ ChildName .ObjectMeta.Name `-inference-pool` }}'
              port: 8000
              weight: 1
            filters:
            - type: URLRewrite
              urlRewrite:
                path:
                  replacePrefixMatch: /v1/chat/completions
                  type: ReplacePrefixMatch
            matches:
            - path:
                type: PathPrefix
                value: /publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}/v1/chat/completions
            name: v1-chat-completions-publisher-path
            timeouts:
              backendRequest: 0s
              request: 0s
          - backendRefs:
            - group: inference.networking.k8s.io
              kind: InferencePool
              name: '{{ ChildName .ObjectMeta.Name `-inference-pool` }}'
              port: 8000
              weight: 1
            filters:
            - type: URLRewrite
              urlRewrite:
                path:
                  replacePrefixMatch: /v1/responses
                  type: ReplacePrefixMatch
            matches:
            - path:
                type: PathPrefix
                value: /publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}/v1/responses
            name: v1-responses-publisher-path
            timeouts:
              backendRequest: 0s
              request: 0s
          - backendRefs:
            - group: inference.networking.k8s.io
              kind: InferencePool
              name: '{{ ChildName .ObjectMeta.Name `-inference-pool` }}'
              port: 8000
              weight: 1
            filters:
            - type: URLRewrite
              urlRewrite:
                path:
                  replacePrefixMatch: /v1/messages
                  type: ReplacePrefixMatch
            matches:
            - path:
                type: PathPrefix
                value: /publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}/v1/messages
            name: v1-messages-publisher-path
            timeouts:
              backendRequest: 0s
              request: 0s
          - backendRefs:
            - group: inference.networking.k8s.io
              kind: InferencePool
              name: '{{ ChildName .ObjectMeta.Name `-inference-pool` }}'
              port: 8000
              weight: 1
            filters:
            - type: URLRewrite
              urlRewrite:
                path:
                  replacePrefixMatch: /v1/audio
                  type: ReplacePrefixMatch
            matches:
            - path:
                type: PathPrefix
                value: /publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}/v1/audio
            name: v1-audio-publisher-path
            timeouts:
              backendRequest: 0s
              request: 600s
          - backendRefs:
            - group: inference.networking.k8s.io
              kind: InferencePool
              name: '{{ ChildName .ObjectMeta.Name `-inference-pool` }}'
              port: 8000
              weight: 1
            filters:
            - type: URLRewrite
              urlRewrite:
                path:
                  replacePrefixMatch: /v1/images
                  type: ReplacePrefixMatch
            matches:
            - path:
                type: PathPrefix
                value: /publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}/v1/images
            name: v1-images-publisher-path
            timeouts:
              backendRequest: 0s
              request: 600s
          - backendRefs:
            - kind: Service
              name: '{{ ChildName .ObjectMeta.Name `-kserve-workload-svc` }}'
              port: 8000
              weight: 1
            filters:
            - type: URLRewrite
              urlRewrite:
                path:
                  replacePrefixMatch: /
                  type: ReplacePrefixMatch
            matches:
            - path:
                type: PathPrefix
                value: /publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}
            name: v1-publisher-path-catch-all
            timeouts:
              backendRequest: 0s
              request: 0s
          - backendRefs:
            - kind: Service
              name: '{{ ChildName .ObjectMeta.Name `-kserve-workload-svc` }}'
              port: 8000
              weight: 1
            filters:
            - type: URLRewrite
              urlRewrite:
                path:
                  replacePrefixMatch: /
                  type: ReplacePrefixMatch
            matches:
            - path:
                type: PathPrefix
                value: /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}
            name: v1-catch-all-path
            timeouts:
              backendRequest: 0s
              request: 0s
          - backendRefs:
            - kind: Service
              name: '{{ ChildName .ObjectMeta.Name `-kserve-workload-svc` }}'
              port: 8000
              weight: 1
            matches:
            - headers:
              - name: '{{ .GlobalConfig.ModelBasedRoutingHeaderName }}'
                type: Exact
                value: publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name
                  }}
            name: v1-catch-all-model-routing
            timeouts:
              backendRequest: 0s
              request: 0s
---
apiVersion: serving.kserve.io/v1alpha2
kind: LLMInferenceServiceConfig
metadata:
  name: kserve-config-llm-scheduler
  namespace: kserve
spec:
  router:
    scheduler:
      annotations:
        app.kubernetes.io/version: 1.1.0
      pool:
        spec:
          endpointPickerRef:
            failureMode: FailOpen
            kind: Service
            name: '{{ ChildName .ObjectMeta.Name `-epp-service` }}'
            port:
              number: 9002
          selector:
            matchLabels:
              app.kubernetes.io/name: '{{ .ObjectMeta.Name }}'
              app.kubernetes.io/part-of: llminferenceservice
              kserve.io/component: workload
          targetPorts:
          - number: 8000
      template:
        containers:
        - command:
          - /app/epp
          - --pool-name
          - '{{ ChildName .ObjectMeta.Name `-inference-pool` }}'
          - --pool-namespace
          - '{{ .ObjectMeta.Namespace }}'
          - --zap-encoder
          - json
          - --grpc-port
          - "9002"
          - --grpc-health-port
          - "9003"
          - '{{ if .GlobalConfig.EnableTLS }}--enable-cert-reload=true{{- end }}'
          - '{{ if .GlobalConfig.EnableTLS }}--secure-serving=true{{- end }}'
          - '{{ if .GlobalConfig.EnableTLS }}--model-server-metrics-scheme=https{{-
            end }}'
          - '{{ if .GlobalConfig.EnableTLS }}--cert-path=/var/run/kserve/tls{{- end
            }}'
          - '{{ if .GlobalConfig.EnableTLS }}--metrics-cert-dir=/var/run/kserve/tls{{-
            end }}'
          - '{{ if .GlobalConfig.TLSMinVersion }}--tls-min-version={{ .GlobalConfig.TLSMinVersion
            }}{{ else }}__KSERVE_OMIT_ARG__{{ end }}'
          - '{{ if .GlobalConfig.TLSCipherSuites }}--tls-cipher-suites={{ .GlobalConfig.TLSCipherSuites
            }}{{ else }}__KSERVE_OMIT_ARG__{{ end }}'
          - '{{ if .GlobalConfig.EPPMaxRequestBodySize }}--max-request-body-size={{
            .GlobalConfig.EPPMaxRequestBodySize }}{{ else }}--max-request-body-size=0{{
            end }}'
          env:
          - name: SSL_CERT_DIR
            value: /var/run/kserve/tls:/var/run/secrets/kubernetes.io/serviceaccount:/etc/pki/tls/certs
          - name: GOMEMLIMIT
            value: '{{ eppGOMEMLIMIT .Spec.Router }}'
          image: ghcr.io/llm-d/llm-d-router-endpoint-picker:v1.1.0
          imagePullPolicy: IfNotPresent
          lifecycle:
            preStop:
              exec:
                command:
                - /bin/sleep
                - "15"
          livenessProbe:
            failureThreshold: 3
            grpc:
              port: 9003
              service: liveness
            initialDelaySeconds: 5
            periodSeconds: 10
            successThreshold: 1
            timeoutSeconds: 1
          name: main
          ports:
          - containerPort: 9002
            name: grpc
            protocol: TCP
          - containerPort: 9003
            name: grpc-health
            protocol: TCP
          - containerPort: 9090
            name: metrics
            protocol: TCP
          - containerPort: 5557
            name: zmq
            protocol: TCP
          readinessProbe:
            failureThreshold: 3
            grpc:
              port: 9003
              service: readiness
            initialDelaySeconds: 30
            periodSeconds: 10
            successThreshold: 1
            timeoutSeconds: 1
          resources:
            limits:
              cpu: 6
              memory: 16Gi
            requests:
              cpu: 1
              memory: 2Gi
          securityContext:
            allowPrivilegeEscalation: false
            capabilities:
              drop:
              - ALL
            readOnlyRootFilesystem: true
            runAsNonRoot: true
            seccompProfile:
              type: RuntimeDefault
          terminationMessagePath: /dev/termination-log
          terminationMessagePolicy: FallbackToLogsOnError
          volumeMounts:
          - mountPath: /var/run/kserve/tls
            name: tls-certs
            readOnly: true
        dnsPolicy: ClusterFirst
        restartPolicy: Always
        terminationGracePeriodSeconds: 60
        volumes:
        - name: tls-certs
          secret:
            secretName: '{{ ChildName .ObjectMeta.Name `-kserve-self-signed-certs`
              }}'
---
apiVersion: serving.kserve.io/v1alpha2
kind: LLMInferenceServiceConfig
metadata:
  name: kserve-config-llm-scheduler-eppconfig-default
  namespace: kserve
spec:
  router:
    scheduler:
      config:
        inline:
          apiVersion: llm-d.ai/v1
          kind: EndpointPickerConfig
          plugins:
          - type: approx-prefix-cache-producer
          - type: inflight-load-producer
          - type: prefix-cache-affinity-filter
          - type: token-load-scorer
          schedulingProfiles:
          - name: default
            plugins:
            - pluginRef: prefix-cache-affinity-filter
            - pluginRef: token-load-scorer
---
apiVersion: serving.kserve.io/v1alpha2
kind: LLMInferenceServiceConfig
metadata:
  name: kserve-config-llm-scheduler-eppconfig-default-pd
  namespace: kserve
spec:
  router:
    scheduler:
      config:
        inline:
          apiVersion: llm-d.ai/v1
          kind: EndpointPickerConfig
          plugins:
          - type: always-disagg-pd-decider
          - parameters:
              deciders:
                prefill: always-disagg-pd-decider
            type: disagg-profile-handler
          - type: prefill-filter
          - type: decode-filter
          - type: approx-prefix-cache-producer
          - type: inflight-load-producer
          - type: prefix-cache-affinity-filter
          - type: token-load-scorer
          - type: active-request-scorer
          - type: max-score-picker
          schedulingProfiles:
          - name: prefill
            plugins:
            - pluginRef: prefill-filter
            - pluginRef: prefix-cache-affinity-filter
            - pluginRef: token-load-scorer
            - pluginRef: max-score-picker
          - name: decode
            plugins:
            - pluginRef: decode-filter
            - pluginRef: active-request-scorer
            - pluginRef: max-score-picker
---
apiVersion: serving.kserve.io/v1alpha2
kind: LLMInferenceServiceConfig
metadata:
  name: kserve-config-llm-scheduler-eppconfig-modality
  namespace: kserve
spec:
  router:
    scheduler:
      config:
        inline:
          apiVersion: llm-d.ai/v1
          kind: EndpointPickerConfig
          plugins:
          - type: active-request-scorer
          - type: max-score-picker
          schedulingProfiles:
          - name: default
            plugins:
            - pluginRef: active-request-scorer
            - pluginRef: max-score-picker
---
apiVersion: serving.kserve.io/v1alpha2
kind: LLMInferenceServiceConfig
metadata:
  annotations:
    internal.serving.kserve.io/kv-cache-shm-percent-of-cpu: "120"
  name: kserve-config-llm-template
  namespace: kserve
spec:
  annotations:
    serving.kserve.io/model-based-routing-enabled: "true"
  template:
    containers:
    - image: ghcr.io/llm-d-incubation/kv-cache-evictor@sha256:3a3d2458d89fc40392b47b6e209c60932311c92933d8682505073dcd29b4e499
      imagePullPolicy: IfNotPresent
      name: pvc-evictor
      resources:
        limits:
          cpu: "4"
          memory: 2Gi
        requests:
          cpu: "1"
          memory: 1Gi
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop:
          - ALL
        runAsNonRoot: true
    - command:
      - /bin/bash
      - -c
      - |-
        if [ "$KSERVE_INFER_ROCE" = "true" ]; then
          echo "Trying to infer RoCE configs ... "
          grep -H . /sys/class/infiniband/*/ports/*/gids/* 2>/dev/null
          grep -H . /sys/class/infiniband/*/ports/*/gid_attrs/types/* 2>/dev/null

          cat /proc/driver/nvidia/params

          KSERVE_INFER_IB_GID_INDEX_GREP=${KSERVE_INFER_IB_GID_INDEX_GREP:-"RoCE v2"}

          echo "[Infer RoCE] Discovering active HCAs ..."
          active_hcas=()
          # Loop through all mlx5 devices found in sysfs
          for hca_dir in /sys/class/infiniband/mlx5_*; do
              # Ensure it's a directory before proceeding
              if [ -d "$hca_dir" ]; then
                  hca_name=$(basename "$hca_dir")
                  port_state_file="$hca_dir/ports/1/state" # Assume port 1
                  type_file="$hca_dir/ports/1/gid_attrs/types/*"

                  echo "[Infer RoCE] Check if the port state file ${port_state_file} exists and contains 'ACTIVE'"
                  if [ -f "$port_state_file" ] && grep -q "ACTIVE" "$port_state_file" && grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" ${type_file} 2>/dev/null; then
                      echo "[Infer RoCE] Found active HCA: $hca_name"
                      active_hcas+=("$hca_name")
                  else
                      echo "[Infer RoCE] Skipping inactive or down HCA: $hca_name"
                  fi
              fi
          done

          # Check if we found any active HCAs
          if [ ${#active_hcas[@]} -gt 0 ]; then
              # Join the array elements with a comma
              hca_port_pairs=()
              for hca in "${active_hcas[@]}"; do
                hca_port_pairs+=("${hca}:1")
              done

              active_hca_list=$(IFS=,; echo "${active_hcas[*]}")
              hca_port_pairs_list=$(IFS=,; echo "${hca_port_pairs[*]}")
              echo "[Infer RoCE] Setting active HCAs: ${active_hca_list}"
              export NCCL_IB_HCA=${NCCL_IB_HCA:-${active_hca_list}}
              export NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST:-${hca_port_pairs_list}}
              export UCX_NET_DEVICES=${UCX_NET_DEVICES:-${hca_port_pairs_list}}

              echo "[Infer RoCE] NCCL_IB_HCA=${NCCL_IB_HCA}"
              echo "[Infer RoCE] NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST}"
              echo "[Infer RoCE] UCX_NET_DEVICES=${UCX_NET_DEVICES}"
          else
              echo "[Infer RoCE] WARNING: No active RoCE HCAs found. NCCL_IB_HCA will not be set."
          fi

          if [ ${#active_hcas[@]} -gt 0 ]; then
              echo "[Infer RoCE] Finding GID_INDEX for each active HCA (SR-IOV compatible)..."

              # For SR-IOV environments, find the most common IPv4 RoCE v2 GID index across all HCAs
              declare -A gid_index_count
              declare -A hca_gid_index

              for hca_name in "${active_hcas[@]}"; do
                  echo "[Infer RoCE] Processing HCA: ${hca_name}"

                  # Find all RoCE v2 IPv4 GIDs for this HCA and count by index
                  for tpath in /sys/class/infiniband/${hca_name}/ports/1/gid_attrs/types/*; do
                      if grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" "$tpath" 2>/dev/null; then
                          idx=$(basename "$tpath")
                          gid_file="/sys/class/infiniband/${hca_name}/ports/1/gids/${idx}"
                          # Check for IPv4 GID (contains ffff:)
                          if [ -f "$gid_file" ] && grep -q "ffff:" "$gid_file"; then
                              gid_value=$(cat "$gid_file" 2>/dev/null || echo "")
                              echo "[Infer RoCE] Found IPv4 RoCE v2 GID for ${hca_name}: index=${idx}, gid=${gid_value}"
                              hca_gid_index["${hca_name}"]="${idx}"
                              gid_index_count["${idx}"]=$((${gid_index_count["${idx}"]} + 1))
                              break  # Use first found IPv4 GID per HCA
                          fi
                      fi
                  done
              done

              # Find the most common GID index (most likely to be consistent across nodes)
              best_gid_index=""
              max_count=0
              for idx in "${!gid_index_count[@]}"; do
                  count=${gid_index_count["${idx}"]}
                  echo "[Infer RoCE] GID_INDEX ${idx} found on ${count} HCAs"
                  if [ $count -gt $max_count ]; then
                      max_count=$count
                      best_gid_index="$idx"
                  fi
              done

              # Use deterministic fallback if tied - prefer index 3 (SR-IOV standard)
              if [ ${#gid_index_count[@]} -gt 1 ]; then
                  echo "[Infer RoCE] Multiple GID indices found, selecting most common: ${best_gid_index}"
                  # If there's a tie, prefer index 3 as it's most common in SR-IOV setups
                  if [ -n "${gid_index_count['3']}" ] && [ "${gid_index_count['3']}" -eq "$max_count" ]; then
                      best_gid_index="3"
                      echo "[Infer RoCE] Using deterministic fallback: GID_INDEX=3 (SR-IOV standard)"
                  fi
              fi

              # Check if GID_INDEX is already set via environment variables
              if [ -n "${NCCL_IB_GID_INDEX}" ]; then
                  echo "[Infer RoCE] Using pre-configured NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX} from environment"
                  export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                  export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                  echo "[Infer RoCE] Using pre-configured GID_INDEX=${NCCL_IB_GID_INDEX} for NCCL, NVSHMEM, and UCX"
              elif [ -n "$best_gid_index" ]; then
                  echo "[Infer RoCE] Selected GID_INDEX: ${best_gid_index} (found on ${max_count} HCAs)"

                  export NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX:-$best_gid_index}
                  export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$best_gid_index}
                  export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$best_gid_index}

                  echo "[Infer RoCE] Exported GID_INDEX=${best_gid_index} for NCCL, NVSHMEM, and UCX"
              else
                  echo "[Infer RoCE] ERROR: No valid IPv4 ${KSERVE_INFER_IB_GID_INDEX_GREP} GID_INDEX found on any HCA."
              fi
          else
              echo "[Infer RoCE] No active HCAs found, skipping GID_INDEX inference."
          fi
        fi

        # --disable-access-log-for-endpoints landed in vLLM 0.16.0 (vllm-project/vllm#30011).
        # Older versions still need the blanket --disable-uvicorn-access-log.
        ACCESS_LOG_ARGS="--disable-uvicorn-access-log"
        VLLM_VERSION=$(vllm --version 2>/dev/null | tail -1 | awk '{print $NF}')
        echo "[access-log-detect] vllm version='${VLLM_VERSION}'"
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.16.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.16.0" ]; then
          ACCESS_LOG_ARGS="--disable-access-log-for-endpoints /health,/metrics,/ping"
        fi
        echo "[access-log-detect] selected ACCESS_LOG_ARGS='${ACCESS_LOG_ARGS}'"


        # The vLLM Rust frontend, forced on with VLLM_USE_RUST_FRONTEND (parsed by
        # vLLM as bool(int(value)); any non-zero integer selects it), exits at startup
        # when it receives an argument on its unsupported list instead of ignoring it.
        # --root-path is redundant for these pods: the router's catch-all rule rewrites
        # the /<namespace>/<name> prefix away before requests reach the pod.
        # Python-frontend launches keep the full argument set.
        ROOT_PATH_ARGS="--root-path /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}"
        SSL_REFRESH_ARGS="--enable-ssl-refresh"
        RUST_FRONTEND_ENV="$(printf '%s' "${VLLM_USE_RUST_FRONTEND:-0}" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')"
        # Matched as a decimal integer, never evaluated: $(( )) reads 08 and 09 as
        # octal and fails the launch, while vLLM's int() parse is decimal.
        if [[ "$RUST_FRONTEND_ENV" =~ ^[+-]?[0-9]+$ ]] && [[ ! "$RUST_FRONTEND_ENV" =~ ^[+-]?0+$ ]]; then
          ROOT_PATH_ARGS=""
          echo "[rust-frontend] skipping --root-path: the router rewrites the path prefix before it reaches the pod" >&2
          # The Rust frontend reloads certificates since vLLM 0.36.0 (vllm-project/vllm#47362).
          if [[ ! "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] || [ "$(printf '%s\n%s\n' "0.36.0" "${VLLM_VERSION}" | sort -V | head -1)" != "0.36.0" ]; then
            SSL_REFRESH_ARGS=""
            echo "[rust-frontend] skipping --enable-ssl-refresh: the Rust frontend reloads certificates only since vLLM 0.36.0" >&2
          fi
          # The Rust frontend has no tracing (vllm-project/vllm#44757). The controller adds these
          # flags for spec.tracing when it cannot see the variable: envFrom, valueFrom, image ENV.
          KEPT_ARGS=()
          while [ $# -gt 0 ]; do
            case "$1" in
              --otlp[-_]traces[-_]endpoint*|--collect[-_]detailed[-_]traces*)
                echo "[rust-frontend] warning: skipping ${1%%=*}: the Rust frontend does not support tracing, so vLLM sends no traces" >&2
                while [ $# -gt 1 ] && [[ "$2" != -* ]]; do shift; done
                ;;
              *) KEPT_ARGS+=("$1") ;;
            esac
            shift
          done
          set -- "${KEPT_ARGS[@]}"
        fi

        {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}# Probe the flag itself because product images may report a product version.
        TLS_CIPHER_ARGS=""
        # --ssl-ciphers was added in vLLM 0.15.0; keep the probe for product builds with differing flags.
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.15.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.15.0" ]; then
          TLS_CIPHER_HELP="$(vllm serve --help=all 2>&1 || true)"
          case "${TLS_CIPHER_HELP}" in
            *--ssl-ciphers*) TLS_CIPHER_ARGS="--ssl-ciphers {{ .GlobalConfig.TLSCipherSuitesOpenSSL }}" ;;
            *) echo "[tls-profile] warning: this vLLM does not support --ssl-ciphers; continuing without the configured cipher policy" >&2 ;;
          esac
        else
          echo "[tls-profile] warning: vLLM ${VLLM_VERSION} is older than 0.15.0 and does not support --ssl-ciphers; continuing without the configured cipher policy" >&2
        fi
        {{ end }}

        # --shutdown-timeout landed in vLLM 0.18.0 (vllm-project/vllm#36666).
        SHUTDOWN_TIMEOUT_ARGS=""
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.18.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.18.0" ]; then
          SHUTDOWN_TIMEOUT_ARGS="--shutdown-timeout {{ shutdownTimeout .Spec.Template 15 }}"
        fi

        # A user-supplied --kv-transfer-config always wins; KServe only fills the flag when it is unset.
        KV_TRANSFER_ARGS=""
        if [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv-transfer-config"* ]] && [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv_transfer_config"* ]] && [[ "$*" != *"--kv-transfer-config"* ]] && [[ "$*" != *"--kv_transfer_config"* ]]; then
          # KSERVE_KV_TRANSFER_ARGS is set as a container env var by the config template;
          # it is empty (no-op) when KV cache offloading is not configured.
          if [ -n "${KSERVE_KV_TRANSFER_ARGS:-}" ]; then
            # --kv-transfer-config with OffloadingConnector requires vLLM 0.22.0+ (vllm-project/vllm#40020).
            if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.22.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.22.0" ]; then
              KV_TRANSFER_ARGS="${KSERVE_KV_TRANSFER_ARGS}"
            fi
          fi
        fi

        eval "exec vllm serve ${KSERVE_MODEL_ARGS:-/mnt/models} \
          --served-model-name "{{ .Spec.Model.Name }}" "publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name }}" \
          --port 8000 \
          ${ROOT_PATH_ARGS} \
          ${ACCESS_LOG_ARGS} \
          ${SHUTDOWN_TIMEOUT_ARGS} \
          ${KV_TRANSFER_ARGS} \
          {{- if and .Spec.Parallelism .Spec.Parallelism.Tensor }} --tensor-parallel-size {{ .Spec.Parallelism.Tensor }}{{- end }} \
          {{ if .GlobalConfig.EnableTLS }}${SSL_REFRESH_ARGS}{{- end }} \
          {{ if .GlobalConfig.EnableTLS }}--ssl-certfile /var/run/kserve/tls/tls.crt{{- end }} \
          {{ if .GlobalConfig.EnableTLS }}--ssl-keyfile /var/run/kserve/tls/tls.key{{- end }} \
          {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}${TLS_CIPHER_ARGS}{{- end }} \
          ${VLLM_ADDITIONAL_ARGS} \
          \"\$@\""
      - --
      env:
      - name: KSERVE_ARGS_CONFIG_VERSION
        value: "1"
      - name: KSERVE_KV_TRANSFER_ARGS
        value: ""
      - name: KSERVE_MODEL_ARGS
        value: ""
      - name: HOME
        value: /home
      - name: VLLM_LOGGING_LEVEL
        value: INFO
      - name: HF_HUB_CACHE
        value: /models
      image: vllm/vllm-openai:v0.34.0
      imagePullPolicy: IfNotPresent
      lifecycle:
        preStop:
          exec:
            command:
            - /bin/sleep
            - "15"
      livenessProbe:
        failureThreshold: 10
        httpGet:
          path: /health
          port: 8000
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        periodSeconds: 10
        timeoutSeconds: 1
      name: main
      ports:
      - containerPort: 8000
        protocol: TCP
      readinessProbe:
        failureThreshold: 2
        httpGet:
          path: /health
          port: 8000
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        periodSeconds: 1
        timeoutSeconds: 1
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop:
          - ALL
        readOnlyRootFilesystem: false
        runAsNonRoot: true
        runAsUser: 2000
        seccompProfile:
          type: RuntimeDefault
      startupProbe:
        failureThreshold: 60
        httpGet:
          path: /health
          port: 8000
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        periodSeconds: 10
      terminationMessagePath: /dev/termination-log
      terminationMessagePolicy: FallbackToLogsOnError
      volumeMounts:
      - mountPath: /home
        name: home
      - mountPath: /tmp
        name: tmp-dir
      - mountPath: /dev/shm
        name: dshm
      - mountPath: /models
        name: model-cache
      - mountPath: /var/run/kserve/tls
        name: tls-certs
        readOnly: true
    terminationGracePeriodSeconds: 60
    volumes:
    - emptyDir: {}
      name: home
    - emptyDir:
        medium: Memory
        sizeLimit: 1Gi
      name: dshm
    - emptyDir: {}
      name: model-cache
    - emptyDir: {}
      name: tmp-dir
    - name: tls-certs
      secret:
        secretName: '{{ ChildName .ObjectMeta.Name `-kserve-self-signed-certs` }}'
---
apiVersion: serving.kserve.io/v1alpha2
kind: LLMInferenceServiceConfig
metadata:
  name: kserve-config-llm-tokenizer
  namespace: kserve
spec:
  router:
    scheduler:
      tokenizer:
        template:
          automountServiceAccountToken: false
          containers:
          - args: []
            command:
            - /bin/bash
            - -c
            - |-
              VLLM_VERSION=$(vllm --version 2>/dev/null | tail -1 | awk '{print $NF}')
              {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}TLS_CIPHER_ARGS=""
              # --ssl-ciphers was added in vLLM 0.15.0; keep the probe for product builds with differing flags.
              if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.15.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.15.0" ]; then
                TLS_CIPHER_HELP="$(vllm launch render --help=all 2>&1 || true)"
                case "${TLS_CIPHER_HELP}" in
                  *--ssl-ciphers*) TLS_CIPHER_ARGS="--ssl-ciphers {{ .GlobalConfig.TLSCipherSuitesOpenSSL }}" ;;
                  *) echo "[tls-profile] warning: this vLLM does not support --ssl-ciphers; continuing without the configured cipher policy" >&2 ;;
                esac
              else
                echo "[tls-profile] warning: vLLM ${VLLM_VERSION} is older than 0.15.0 and does not support --ssl-ciphers; continuing without the configured cipher policy" >&2
              fi
              {{ end }}
              exec vllm launch render /mnt/models/base \
                --served-model-name "{{ .Spec.Model.Name }}" "publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name }}" /mnt/models/base \
                --port=8000 \
                {{ if .GlobalConfig.EnableTLS }}--enable-ssl-refresh \
                --ssl-certfile /var/run/kserve/tls/tls.crt \
                --ssl-keyfile /var/run/kserve/tls/tls.key{{ end }} \
                {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}${TLS_CIPHER_ARGS}{{ end }} \
                "$@"
            - --
            env:
            - name: KSERVE_TRACING_CONFIG_VERSION
              value: "1"
            - name: KSERVE_PULL_SECRETS_CONFIG_VERSION
              value: "1"
            - name: HF_HOME
              value: /tmp/hf
            - name: DO_NOT_TRACK
              value: "1"
            image: docker.io/vllm/vllm-openai-cpu:v0.31.0
            imagePullPolicy: IfNotPresent
            name: main
            ports:
            - containerPort: 8000
              name: render-http
              protocol: TCP
            readinessProbe:
              failureThreshold: 60
              httpGet:
                path: /health
                port: render-http
                scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end
                  }}'
              initialDelaySeconds: 30
              periodSeconds: 10
              timeoutSeconds: 5
            resources:
              limits:
                cpu: "4"
                memory: 12Gi
              requests:
                cpu: "1"
                memory: 4Gi
            securityContext:
              allowPrivilegeEscalation: false
              capabilities:
                drop:
                - ALL
              readOnlyRootFilesystem: true
              runAsNonRoot: false
              seccompProfile:
                type: RuntimeDefault
            terminationMessagePath: /dev/termination-log
            terminationMessagePolicy: FallbackToLogsOnError
            volumeMounts:
            - mountPath: /tmp
              name: tmp-dir
            - mountPath: /var/run/kserve/tls
              name: tls-certs
              readOnly: true
          dnsPolicy: ClusterFirst
          restartPolicy: Always
          volumes:
          - emptyDir: {}
            name: tmp-dir
          - name: tls-certs
            secret:
              secretName: '{{ ChildName .ObjectMeta.Name `-kserve-self-signed-certs`
                }}'
---
apiVersion: serving.kserve.io/v1alpha2
kind: LLMInferenceServiceConfig
metadata:
  name: kserve-config-llm-tracing
  namespace: kserve
spec:
  tracing:
    exporter: otlp
    exporterEndpoint: http://otel-collector:4317
    sampler: parentbased_traceidratio
    samplerArg: "0.05"
---
apiVersion: serving.kserve.io/v1alpha2
kind: LLMInferenceServiceConfig
metadata:
  annotations:
    internal.serving.kserve.io/kv-cache-shm-percent-of-cpu: "120"
  name: kserve-config-llm-worker-data-parallel
  namespace: kserve
spec:
  annotations:
    serving.kserve.io/model-based-routing-enabled: "true"
  template:
    containers:
    - image: ghcr.io/llm-d-incubation/kv-cache-evictor@sha256:3a3d2458d89fc40392b47b6e209c60932311c92933d8682505073dcd29b4e499
      imagePullPolicy: IfNotPresent
      name: pvc-evictor
      resources:
        limits:
          cpu: "4"
          memory: 2Gi
        requests:
          cpu: "1"
          memory: 1Gi
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop:
          - ALL
        runAsNonRoot: true
    - command:
      - /bin/bash
      - -c
      - |-
        # In some versions, ZMQ bind doesn't resolve the address through DNS
        # Retry DP_ADDRESS resolution (configurable attempts, default 30)
        RESOLVE_ATTEMPTS=${DP_ADDRESS_RESOLVE_ATTEMPTS:-30}
        for ((i=1; i<=RESOLVE_ATTEMPTS; i++)); do
          DP_ADDRESS=$(getent hosts ${LWS_LEADER_ADDRESS} | cut -d' ' -f1)
          if [ -n "$DP_ADDRESS" ]; then
            echo "DP_ADDRESS=${DP_ADDRESS} (resolved on attempt $i)"
            break
          else
            echo "DP_ADDRESS resolution failed on attempt $i, retrying..."
            sleep 1
          fi
        done

        if [ -z "$DP_ADDRESS" ]; then
          echo "WARNING: Failed to resolve DP_ADDRESS after ${RESOLVE_ATTEMPTS} attempts, falling back to LWS_LEADER_ADDRESS"
          DP_ADDRESS=${LWS_LEADER_ADDRESS}
          echo "DP_ADDRESS=${DP_ADDRESS} (fallback)"
        fi

        if [ "$KSERVE_INFER_ROCE" = "true" ]; then
          echo "Trying to infer RoCE configs ... "
          grep -H . /sys/class/infiniband/*/ports/*/gids/* 2>/dev/null
          grep -H . /sys/class/infiniband/*/ports/*/gid_attrs/types/* 2>/dev/null

          cat /proc/driver/nvidia/params

          KSERVE_INFER_IB_GID_INDEX_GREP=${KSERVE_INFER_IB_GID_INDEX_GREP:-"RoCE v2"}

          echo "[Infer RoCE] Discovering active HCAs ..."
          active_hcas=()
          # Loop through all mlx5 devices found in sysfs
          for hca_dir in /sys/class/infiniband/mlx5_*; do
              # Ensure it's a directory before proceeding
              if [ -d "$hca_dir" ]; then
                  hca_name=$(basename "$hca_dir")
                  port_state_file="$hca_dir/ports/1/state" # Assume port 1
                  type_file="$hca_dir/ports/1/gid_attrs/types/*"

                  echo "[Infer RoCE] Check if the port state file ${port_state_file} exists and contains 'ACTIVE'"
                  if [ -f "$port_state_file" ] && grep -q "ACTIVE" "$port_state_file" && grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" ${type_file} 2>/dev/null; then
                      echo "[Infer RoCE] Found active HCA: $hca_name"
                      active_hcas+=("$hca_name")
                  else
                      echo "[Infer RoCE] Skipping inactive or down HCA: $hca_name"
                  fi
              fi
          done

          # Check if we found any active HCAs
          if [ ${#active_hcas[@]} -gt 0 ]; then
              # Join the array elements with a comma
              hca_port_pairs=()
              for hca in "${active_hcas[@]}"; do
                hca_port_pairs+=("${hca}:1")
              done

              active_hca_list=$(IFS=,; echo "${active_hcas[*]}")
              hca_port_pairs_list=$(IFS=,; echo "${hca_port_pairs[*]}")
              echo "[Infer RoCE] Setting active HCAs: ${active_hca_list}"
              export NCCL_IB_HCA=${NCCL_IB_HCA:-${active_hca_list}}
              export NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST:-${hca_port_pairs_list}}
              export UCX_NET_DEVICES=${UCX_NET_DEVICES:-${hca_port_pairs_list}}

              echo "[Infer RoCE] NCCL_IB_HCA=${NCCL_IB_HCA}"
              echo "[Infer RoCE] NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST}"
              echo "[Infer RoCE] UCX_NET_DEVICES=${UCX_NET_DEVICES}"
          else
              echo "[Infer RoCE] WARNING: No active RoCE HCAs found. NCCL_IB_HCA will not be set."
          fi

          if [ ${#active_hcas[@]} -gt 0 ]; then
              echo "[Infer RoCE] Finding GID_INDEX for each active HCA (SR-IOV compatible)..."

              # For SR-IOV environments, find the most common IPv4 RoCE v2 GID index across all HCAs
              declare -A gid_index_count
              declare -A hca_gid_index

              for hca_name in "${active_hcas[@]}"; do
                  echo "[Infer RoCE] Processing HCA: ${hca_name}"

                  # Find all RoCE v2 IPv4 GIDs for this HCA and count by index
                  for tpath in /sys/class/infiniband/${hca_name}/ports/1/gid_attrs/types/*; do
                      if grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" "$tpath" 2>/dev/null; then
                          idx=$(basename "$tpath")
                          gid_file="/sys/class/infiniband/${hca_name}/ports/1/gids/${idx}"
                          # Check for IPv4 GID (contains ffff:)
                          if [ -f "$gid_file" ] && grep -q "ffff:" "$gid_file"; then
                              gid_value=$(cat "$gid_file" 2>/dev/null || echo "")
                              echo "[Infer RoCE] Found IPv4 RoCE v2 GID for ${hca_name}: index=${idx}, gid=${gid_value}"
                              hca_gid_index["${hca_name}"]="${idx}"
                              gid_index_count["${idx}"]=$((${gid_index_count["${idx}"]} + 1))
                              break  # Use first found IPv4 GID per HCA
                          fi
                      fi
                  done
              done

              # Find the most common GID index (most likely to be consistent across nodes)
              best_gid_index=""
              max_count=0
              for idx in "${!gid_index_count[@]}"; do
                  count=${gid_index_count["${idx}"]}
                  echo "[Infer RoCE] GID_INDEX ${idx} found on ${count} HCAs"
                  if [ $count -gt $max_count ]; then
                      max_count=$count
                      best_gid_index="$idx"
                  fi
              done

              # Use deterministic fallback if tied - prefer index 3 (SR-IOV standard)
              if [ ${#gid_index_count[@]} -gt 1 ]; then
                  echo "[Infer RoCE] Multiple GID indices found, selecting most common: ${best_gid_index}"
                  # If there's a tie, prefer index 3 as it's most common in SR-IOV setups
                  if [ -n "${gid_index_count['3']}" ] && [ "${gid_index_count['3']}" -eq "$max_count" ]; then
                      best_gid_index="3"
                      echo "[Infer RoCE] Using deterministic fallback: GID_INDEX=3 (SR-IOV standard)"
                  fi
              fi

              # Check if GID_INDEX is already set via environment variables
              if [ -n "${NCCL_IB_GID_INDEX}" ]; then
                  echo "[Infer RoCE] Using pre-configured NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX} from environment"
                  export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                  export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                  echo "[Infer RoCE] Using pre-configured GID_INDEX=${NCCL_IB_GID_INDEX} for NCCL, NVSHMEM, and UCX"
              elif [ -n "$best_gid_index" ]; then
                  echo "[Infer RoCE] Selected GID_INDEX: ${best_gid_index} (found on ${max_count} HCAs)"

                  export NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX:-$best_gid_index}
                  export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$best_gid_index}
                  export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$best_gid_index}

                  echo "[Infer RoCE] Exported GID_INDEX=${best_gid_index} for NCCL, NVSHMEM, and UCX"
              else
                  echo "[Infer RoCE] ERROR: No valid IPv4 ${KSERVE_INFER_IB_GID_INDEX_GREP} GID_INDEX found on any HCA."
              fi
          else
              echo "[Infer RoCE] No active HCAs found, skipping GID_INDEX inference."
          fi
        fi

        START_RANK=0

        # --disable-access-log-for-endpoints landed in vLLM 0.16.0 (vllm-project/vllm#30011).
        # Older versions still need the blanket --disable-uvicorn-access-log.
        ACCESS_LOG_ARGS="--disable-uvicorn-access-log"
        VLLM_VERSION=$(vllm --version 2>/dev/null | tail -1 | awk '{print $NF}')
        echo "[access-log-detect] vllm version='${VLLM_VERSION}'"
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.16.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.16.0" ]; then
          ACCESS_LOG_ARGS="--disable-access-log-for-endpoints /health,/metrics,/ping"
        fi
        echo "[access-log-detect] selected ACCESS_LOG_ARGS='${ACCESS_LOG_ARGS}'"

        {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}# Probe the flag itself because product images may report a product version.
        TLS_CIPHER_ARGS=""
        # --ssl-ciphers was added in vLLM 0.15.0; keep the probe for product builds with differing flags.
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.15.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.15.0" ]; then
          TLS_CIPHER_HELP="$(vllm serve --help=all 2>&1 || true)"
          case "${TLS_CIPHER_HELP}" in
            *--ssl-ciphers*) TLS_CIPHER_ARGS="--ssl-ciphers {{ .GlobalConfig.TLSCipherSuitesOpenSSL }}" ;;
            *) echo "[tls-profile] warning: this vLLM does not support --ssl-ciphers; continuing without the configured cipher policy" >&2 ;;
          esac
        else
          echo "[tls-profile] warning: vLLM ${VLLM_VERSION} is older than 0.15.0 and does not support --ssl-ciphers; continuing without the configured cipher policy" >&2
        fi
        {{ end }}

        # --shutdown-timeout landed in vLLM 0.18.0 (vllm-project/vllm#36666).
        SHUTDOWN_TIMEOUT_ARGS=""
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.18.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.18.0" ]; then
          SHUTDOWN_TIMEOUT_ARGS="--shutdown-timeout {{ shutdownTimeout .Spec.Template 15 }}"
        fi

        # A user-supplied --kv-transfer-config always wins; KServe only fills the flag when it is unset.
        KV_TRANSFER_ARGS=""
        if [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv-transfer-config"* ]] && [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv_transfer_config"* ]] && [[ "$*" != *"--kv-transfer-config"* ]] && [[ "$*" != *"--kv_transfer_config"* ]]; then
          # KSERVE_KV_TRANSFER_ARGS is set as a container env var by the config template;
          # it is empty (no-op) when KV cache offloading is not configured.
          if [ -n "${KSERVE_KV_TRANSFER_ARGS:-}" ]; then
            # --kv-transfer-config with OffloadingConnector requires vLLM 0.22.0+ (vllm-project/vllm#40020).
            if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.22.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.22.0" ]; then
              KV_TRANSFER_ARGS="${KSERVE_KV_TRANSFER_ARGS}"
            fi
          fi
        fi


        # The vLLM Rust frontend, forced on with VLLM_USE_RUST_FRONTEND (parsed by
        # vLLM as bool(int(value)); any non-zero integer selects it), exits at startup
        # when it receives an argument on its unsupported list instead of ignoring it.
        # --root-path is redundant for these pods: the router's catch-all rule rewrites
        # the /<namespace>/<name> prefix away before requests reach the pod.
        # Python-frontend launches keep the full argument set.
        ROOT_PATH_ARGS="--root-path /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}"
        SSL_REFRESH_ARGS="--enable-ssl-refresh"
        RUST_FRONTEND_ENV="$(printf '%s' "${VLLM_USE_RUST_FRONTEND:-0}" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')"
        # Matched as a decimal integer, never evaluated: $(( )) reads 08 and 09 as
        # octal and fails the launch, while vLLM's int() parse is decimal.
        if [[ "$RUST_FRONTEND_ENV" =~ ^[+-]?[0-9]+$ ]] && [[ ! "$RUST_FRONTEND_ENV" =~ ^[+-]?0+$ ]]; then
          ROOT_PATH_ARGS=""
          echo "[rust-frontend] skipping --root-path: the router rewrites the path prefix before it reaches the pod" >&2
          # The Rust frontend reloads certificates since vLLM 0.36.0 (vllm-project/vllm#47362).
          if [[ ! "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] || [ "$(printf '%s\n%s\n' "0.36.0" "${VLLM_VERSION}" | sort -V | head -1)" != "0.36.0" ]; then
            SSL_REFRESH_ARGS=""
            echo "[rust-frontend] skipping --enable-ssl-refresh: the Rust frontend reloads certificates only since vLLM 0.36.0" >&2
          fi
          # The Rust frontend has no tracing (vllm-project/vllm#44757). The controller adds these
          # flags for spec.tracing when it cannot see the variable: envFrom, valueFrom, image ENV.
          KEPT_ARGS=()
          while [ $# -gt 0 ]; do
            case "$1" in
              --otlp[-_]traces[-_]endpoint*|--collect[-_]detailed[-_]traces*)
                echo "[rust-frontend] warning: skipping ${1%%=*}: the Rust frontend does not support tracing, so vLLM sends no traces" >&2
                while [ $# -gt 1 ] && [[ "$2" != -* ]]; do shift; done
                ;;
              *) KEPT_ARGS+=("$1") ;;
            esac
            shift
          done
          set -- "${KEPT_ARGS[@]}"
        fi

        {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}TLS_CIPHER_ARGS=""
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.15.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.15.0" ]; then
          TLS_CIPHER_HELP="$(vllm serve --help=all 2>&1 || true)"
          case "${TLS_CIPHER_HELP}" in
            *--ssl-ciphers*) TLS_CIPHER_ARGS="--ssl-ciphers {{ .GlobalConfig.TLSCipherSuitesOpenSSL }}" ;;
            *) echo "[tls-profile] warning: this vLLM does not support --ssl-ciphers; continuing without the configured cipher policy" >&2 ;;
          esac
        else
          echo "[tls-profile] warning: vLLM ${VLLM_VERSION} is older than 0.15.0 and does not support --ssl-ciphers; continuing without the configured cipher policy" >&2
        fi
        {{ end }}eval "exec vllm serve \
          ${KSERVE_MODEL_ARGS:-/mnt/models} \
          --served-model-name "{{ .Spec.Model.Name }}" "publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name }}" \
          --port 8000 \
          ${ROOT_PATH_ARGS} \
          --api-server-count ${VLLM_API_SERVER_COUNT:-8} \
          {{- if and .Spec.Parallelism .Spec.Parallelism.Expert -}}--enable-expert-parallel{{- end }} \
          {{- if and .Spec.Parallelism .Spec.Parallelism.Tensor -}}--tensor-parallel-size {{ .Spec.Parallelism.Tensor }}{{- end }} \
          --data-parallel-size {{ or (and .Spec.Parallelism .Spec.Parallelism.Data) 1 }} \
          --data-parallel-size-local {{ or (and .Spec.Parallelism .Spec.Parallelism.DataLocal) 1 }} \
          --data-parallel-address ${DP_ADDRESS} \
          --data-parallel-rpc-port {{ if and .Spec.Parallelism .Spec.Parallelism.DataRPCPort }}{{ .Spec.Parallelism.DataRPCPort }}{{ else }}5555{{- end }} \
          --data-parallel-start-rank $START_RANK \
          ${ACCESS_LOG_ARGS} \
          ${SHUTDOWN_TIMEOUT_ARGS} \
          ${KV_TRANSFER_ARGS} \
          {{ if .GlobalConfig.EnableTLS }}${SSL_REFRESH_ARGS}{{- end }} \
          {{ if .GlobalConfig.EnableTLS }}--ssl-certfile /var/run/kserve/tls/tls.crt{{- end }} \
          {{ if .GlobalConfig.EnableTLS }}--ssl-keyfile /var/run/kserve/tls/tls.key{{- end }} \
          {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}${TLS_CIPHER_ARGS}{{- end }} \
          ${VLLM_ADDITIONAL_ARGS} \
          \"\$@\""
      - --
      env:
      - name: KSERVE_ARGS_CONFIG_VERSION
        value: "1"
      - name: KSERVE_KV_TRANSFER_ARGS
        value: ""
      - name: KSERVE_MODEL_ARGS
        value: ""
      - name: HOME
        value: /home
      - name: VLLM_LOGGING_LEVEL
        value: INFO
      - name: HF_HUB_CACHE
        value: /models
      image: vllm/vllm-openai:v0.34.0
      imagePullPolicy: IfNotPresent
      lifecycle:
        preStop:
          exec:
            command:
            - /bin/sleep
            - "15"
      livenessProbe:
        failureThreshold: 10
        httpGet:
          path: /health
          port: 8000
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        periodSeconds: 10
        timeoutSeconds: 1
      name: main
      ports:
      - containerPort: 8000
        protocol: TCP
      readinessProbe:
        failureThreshold: 2
        httpGet:
          path: /health
          port: 8000
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        periodSeconds: 1
        timeoutSeconds: 1
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          add:
          - IPC_LOCK
          - SYS_RAWIO
          - NET_RAW
          drop:
          - ALL
        readOnlyRootFilesystem: false
        runAsNonRoot: true
        runAsUser: 2000
        seccompProfile:
          type: RuntimeDefault
      startupProbe:
        failureThreshold: 60
        httpGet:
          path: /health
          port: 8000
          scheme: '{{ if .GlobalConfig.EnableTLS }}HTTPS{{else}}HTTP{{- end }}'
        periodSeconds: 10
      terminationMessagePath: /dev/termination-log
      terminationMessagePolicy: FallbackToLogsOnError
      volumeMounts:
      - mountPath: /home
        name: home
      - mountPath: /tmp
        name: tmp-dir
      - mountPath: /dev/shm
        name: dshm
      - mountPath: /models
        name: model-cache
      - mountPath: /var/run/kserve/tls
        name: tls-certs
        readOnly: true
    terminationGracePeriodSeconds: 60
    volumes:
    - emptyDir: {}
      name: home
    - emptyDir: {}
      name: tmp-dir
    - emptyDir:
        medium: Memory
        sizeLimit: 8Gi
      name: dshm
    - emptyDir: {}
      name: model-cache
    - name: tls-certs
      secret:
        secretName: '{{ ChildName .ObjectMeta.Name `-kserve-self-signed-certs` }}'
  worker:
    containers:
    - command:
      - /bin/bash
      - -c
      - |-
        # In some versions, ZMQ bind doesn't resolve the address through DNS
        # Retry DP_ADDRESS resolution (configurable attempts, default 30)
        RESOLVE_ATTEMPTS=${DP_ADDRESS_RESOLVE_ATTEMPTS:-30}
        for ((i=1; i<=RESOLVE_ATTEMPTS; i++)); do
          DP_ADDRESS=$(getent hosts ${LWS_LEADER_ADDRESS} | cut -d' ' -f1)
          if [ -n "$DP_ADDRESS" ]; then
            echo "DP_ADDRESS=${DP_ADDRESS} (resolved on attempt $i)"
            break
          else
            echo "DP_ADDRESS resolution failed on attempt $i, retrying..."
            sleep 1
          fi
        done

        if [ -z "$DP_ADDRESS" ]; then
          echo "WARNING: Failed to resolve DP_ADDRESS after ${RESOLVE_ATTEMPTS} attempts, falling back to LWS_LEADER_ADDRESS"
          DP_ADDRESS=${LWS_LEADER_ADDRESS}
          echo "DP_ADDRESS=${DP_ADDRESS} (fallback)"
        fi

        if [ "$KSERVE_INFER_ROCE" = "true" ]; then
          echo "Trying to infer RoCE configs ... "
          grep -H . /sys/class/infiniband/*/ports/*/gids/* 2>/dev/null
          grep -H . /sys/class/infiniband/*/ports/*/gid_attrs/types/* 2>/dev/null

          cat /proc/driver/nvidia/params

          KSERVE_INFER_IB_GID_INDEX_GREP=${KSERVE_INFER_IB_GID_INDEX_GREP:-"RoCE v2"}

          echo "[Infer RoCE] Discovering active HCAs ..."
          active_hcas=()
          # Loop through all mlx5 devices found in sysfs
          for hca_dir in /sys/class/infiniband/mlx5_*; do
              # Ensure it's a directory before proceeding
              if [ -d "$hca_dir" ]; then
                  hca_name=$(basename "$hca_dir")
                  port_state_file="$hca_dir/ports/1/state" # Assume port 1
                  type_file="$hca_dir/ports/1/gid_attrs/types/*"

                  echo "[Infer RoCE] Check if the port state file ${port_state_file} exists and contains 'ACTIVE'"
                  if [ -f "$port_state_file" ] && grep -q "ACTIVE" "$port_state_file" && grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" ${type_file} 2>/dev/null; then
                      echo "[Infer RoCE] Found active HCA: $hca_name"
                      active_hcas+=("$hca_name")
                  else
                      echo "[Infer RoCE] Skipping inactive or down HCA: $hca_name"
                  fi
              fi
          done

          # Check if we found any active HCAs
          if [ ${#active_hcas[@]} -gt 0 ]; then
              # Join the array elements with a comma
              hca_port_pairs=()
              for hca in "${active_hcas[@]}"; do
                hca_port_pairs+=("${hca}:1")
              done

              active_hca_list=$(IFS=,; echo "${active_hcas[*]}")
              hca_port_pairs_list=$(IFS=,; echo "${hca_port_pairs[*]}")
              echo "[Infer RoCE] Setting active HCAs: ${active_hca_list}"
              export NCCL_IB_HCA=${NCCL_IB_HCA:-${active_hca_list}}
              export NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST:-${hca_port_pairs_list}}
              export UCX_NET_DEVICES=${UCX_NET_DEVICES:-${hca_port_pairs_list}}

              echo "[Infer RoCE] NCCL_IB_HCA=${NCCL_IB_HCA}"
              echo "[Infer RoCE] NVSHMEM_HCA_LIST=${NVSHMEM_HCA_LIST}"
              echo "[Infer RoCE] UCX_NET_DEVICES=${UCX_NET_DEVICES}"
          else
              echo "[Infer RoCE] WARNING: No active RoCE HCAs found. NCCL_IB_HCA will not be set."
          fi

          if [ ${#active_hcas[@]} -gt 0 ]; then
              echo "[Infer RoCE] Finding GID_INDEX for each active HCA (SR-IOV compatible)..."

              # For SR-IOV environments, find the most common IPv4 RoCE v2 GID index across all HCAs
              declare -A gid_index_count
              declare -A hca_gid_index

              for hca_name in "${active_hcas[@]}"; do
                  echo "[Infer RoCE] Processing HCA: ${hca_name}"

                  # Find all RoCE v2 IPv4 GIDs for this HCA and count by index
                  for tpath in /sys/class/infiniband/${hca_name}/ports/1/gid_attrs/types/*; do
                      if grep -q "${KSERVE_INFER_IB_GID_INDEX_GREP}" "$tpath" 2>/dev/null; then
                          idx=$(basename "$tpath")
                          gid_file="/sys/class/infiniband/${hca_name}/ports/1/gids/${idx}"
                          # Check for IPv4 GID (contains ffff:)
                          if [ -f "$gid_file" ] && grep -q "ffff:" "$gid_file"; then
                              gid_value=$(cat "$gid_file" 2>/dev/null || echo "")
                              echo "[Infer RoCE] Found IPv4 RoCE v2 GID for ${hca_name}: index=${idx}, gid=${gid_value}"
                              hca_gid_index["${hca_name}"]="${idx}"
                              gid_index_count["${idx}"]=$((${gid_index_count["${idx}"]} + 1))
                              break  # Use first found IPv4 GID per HCA
                          fi
                      fi
                  done
              done

              # Find the most common GID index (most likely to be consistent across nodes)
              best_gid_index=""
              max_count=0
              for idx in "${!gid_index_count[@]}"; do
                  count=${gid_index_count["${idx}"]}
                  echo "[Infer RoCE] GID_INDEX ${idx} found on ${count} HCAs"
                  if [ $count -gt $max_count ]; then
                      max_count=$count
                      best_gid_index="$idx"
                  fi
              done

              # Use deterministic fallback if tied - prefer index 3 (SR-IOV standard)
              if [ ${#gid_index_count[@]} -gt 1 ]; then
                  echo "[Infer RoCE] Multiple GID indices found, selecting most common: ${best_gid_index}"
                  # If there's a tie, prefer index 3 as it's most common in SR-IOV setups
                  if [ -n "${gid_index_count['3']}" ] && [ "${gid_index_count['3']}" -eq "$max_count" ]; then
                      best_gid_index="3"
                      echo "[Infer RoCE] Using deterministic fallback: GID_INDEX=3 (SR-IOV standard)"
                  fi
              fi

              # Check if GID_INDEX is already set via environment variables
              if [ -n "${NCCL_IB_GID_INDEX}" ]; then
                  echo "[Infer RoCE] Using pre-configured NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX} from environment"
                  export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                  export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$NCCL_IB_GID_INDEX}
                  echo "[Infer RoCE] Using pre-configured GID_INDEX=${NCCL_IB_GID_INDEX} for NCCL, NVSHMEM, and UCX"
              elif [ -n "$best_gid_index" ]; then
                  echo "[Infer RoCE] Selected GID_INDEX: ${best_gid_index} (found on ${max_count} HCAs)"

                  export NCCL_IB_GID_INDEX=${NCCL_IB_GID_INDEX:-$best_gid_index}
                  export NVSHMEM_IB_GID_INDEX=${NVSHMEM_IB_GID_INDEX:-$best_gid_index}
                  export UCX_IB_GID_INDEX=${UCX_IB_GID_INDEX:-$best_gid_index}

                  echo "[Infer RoCE] Exported GID_INDEX=${best_gid_index} for NCCL, NVSHMEM, and UCX"
              else
                  echo "[Infer RoCE] ERROR: No valid IPv4 ${KSERVE_INFER_IB_GID_INDEX_GREP} GID_INDEX found on any HCA."
              fi
          else
              echo "[Infer RoCE] No active HCAs found, skipping GID_INDEX inference."
          fi
        fi

        START_RANK=$(( ${LWS_WORKER_INDEX:-0} * {{ or (and .Spec.Parallelism .Spec.Parallelism.DataLocal) 1 }} ))

        # --disable-access-log-for-endpoints landed in vLLM 0.16.0 (vllm-project/vllm#30011).
        # Older versions still need the blanket --disable-uvicorn-access-log.
        ACCESS_LOG_ARGS="--disable-uvicorn-access-log"
        VLLM_VERSION=$(vllm --version 2>/dev/null | tail -1 | awk '{print $NF}')
        echo "[access-log-detect] vllm version='${VLLM_VERSION}'"
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.16.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.16.0" ]; then
          ACCESS_LOG_ARGS="--disable-access-log-for-endpoints /health,/metrics,/ping"
        fi
        echo "[access-log-detect] selected ACCESS_LOG_ARGS='${ACCESS_LOG_ARGS}'"

        # --shutdown-timeout landed in vLLM 0.18.0 (vllm-project/vllm#36666).
        SHUTDOWN_TIMEOUT_ARGS=""
        if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.18.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.18.0" ]; then
          SHUTDOWN_TIMEOUT_ARGS="--shutdown-timeout {{ shutdownTimeout .Spec.Worker 15 }}"
        fi

        # A user-supplied --kv-transfer-config always wins; KServe only fills the flag when it is unset.
        KV_TRANSFER_ARGS=""
        if [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv-transfer-config"* ]] && [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv_transfer_config"* ]] && [[ "$*" != *"--kv-transfer-config"* ]] && [[ "$*" != *"--kv_transfer_config"* ]]; then
          # KSERVE_KV_TRANSFER_ARGS is set as a container env var by the config template;
          # it is empty (no-op) when KV cache offloading is not configured.
          if [ -n "${KSERVE_KV_TRANSFER_ARGS:-}" ]; then
            # --kv-transfer-config with OffloadingConnector requires vLLM 0.22.0+ (vllm-project/vllm#40020).
            if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.22.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.22.0" ]; then
              KV_TRANSFER_ARGS="${KSERVE_KV_TRANSFER_ARGS}"
            fi
          fi
        fi


        # The vLLM Rust frontend, forced on with VLLM_USE_RUST_FRONTEND (parsed by
        # vLLM as bool(int(value)); any non-zero integer selects it), exits at startup
        # when it receives an argument on its unsupported list instead of ignoring it.
        # --root-path is redundant for these pods: the router's catch-all rule rewrites
        # the /<namespace>/<name> prefix away before requests reach the pod.
        # Python-frontend launches keep the full argument set.
        ROOT_PATH_ARGS="--root-path /{{ .ObjectMeta.Namespace }}/{{ .ObjectMeta.Name }}"
        SSL_REFRESH_ARGS="--enable-ssl-refresh"
        RUST_FRONTEND_ENV="$(printf '%s' "${VLLM_USE_RUST_FRONTEND:-0}" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')"
        # Matched as a decimal integer, never evaluated: $(( )) reads 08 and 09 as
        # octal and fails the launch, while vLLM's int() parse is decimal.
        if [[ "$RUST_FRONTEND_ENV" =~ ^[+-]?[0-9]+$ ]] && [[ ! "$RUST_FRONTEND_ENV" =~ ^[+-]?0+$ ]]; then
          ROOT_PATH_ARGS=""
          echo "[rust-frontend] skipping --root-path: the router rewrites the path prefix before it reaches the pod" >&2
          # The Rust frontend reloads certificates since vLLM 0.36.0 (vllm-project/vllm#47362).
          if [[ ! "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] || [ "$(printf '%s\n%s\n' "0.36.0" "${VLLM_VERSION}" | sort -V | head -1)" != "0.36.0" ]; then
            SSL_REFRESH_ARGS=""
            echo "[rust-frontend] skipping --enable-ssl-refresh: the Rust frontend reloads certificates only since vLLM 0.36.0" >&2
          fi
          # The Rust frontend has no tracing (vllm-project/vllm#44757). The controller adds these
          # flags for spec.tracing when it cannot see the variable: envFrom, valueFrom, image ENV.
          KEPT_ARGS=()
          while [ $# -gt 0 ]; do
            case "$1" in
              --otlp[-_]traces[-_]endpoint*|--collect[-_]detailed[-_]traces*)
                echo "[rust-frontend] warning: skipping ${1%%=*}: the Rust frontend does not support tracing, so vLLM sends no traces" >&2
                while [ $# -gt 1 ] && [[ "$2" != -* ]]; do shift; done
                ;;
              *) KEPT_ARGS+=("$1") ;;
            esac
            shift
          done
          set -- "${KEPT_ARGS[@]}"
        fi

        eval "exec vllm serve \
          ${KSERVE_MODEL_ARGS:-/mnt/models} \
          --served-model-name "{{ .Spec.Model.Name }}" "publishers/{{ .ObjectMeta.Namespace }}/models/{{ .Spec.Model.Name }}" \
          --port 8000 \
          ${ROOT_PATH_ARGS} \
          {{- if and .Spec.Parallelism .Spec.Parallelism.Expert }}--enable-expert-parallel{{- end }} \
          {{- if and .Spec.Parallelism .Spec.Parallelism.Tensor }}--tensor-parallel-size {{ .Spec.Parallelism.Tensor }}{{- end }} \
          --data-parallel-size {{ or (and .Spec.Parallelism .Spec.Parallelism.Data) 1 }} \
          --data-parallel-size-local {{ or (and .Spec.Parallelism .Spec.Parallelism.DataLocal) 1 }} \
          --data-parallel-address ${DP_ADDRESS} \
          --data-parallel-rpc-port {{ if and .Spec.Parallelism .Spec.Parallelism.DataRPCPort }}{{ .Spec.Parallelism.DataRPCPort }}{{ else }}5555{{- end }} \
          --data-parallel-start-rank $START_RANK \
          --headless \
          ${ACCESS_LOG_ARGS} \
          ${SHUTDOWN_TIMEOUT_ARGS} \
          ${KV_TRANSFER_ARGS} \
          {{ if .GlobalConfig.EnableTLS }}${SSL_REFRESH_ARGS}{{- end }} \
          {{ if .GlobalConfig.EnableTLS }}--ssl-certfile /var/run/kserve/tls/tls.crt{{- end }} \
          {{ if .GlobalConfig.EnableTLS }}--ssl-keyfile /var/run/kserve/tls/tls.key{{- end }} \
          {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}${TLS_CIPHER_ARGS}{{- end }} \
          ${VLLM_ADDITIONAL_ARGS} \
          \"\$@\""
      - --
      env:
      - name: KSERVE_ARGS_CONFIG_VERSION
        value: "1"
      - name: KSERVE_KV_TRANSFER_ARGS
        value: ""
      - name: KSERVE_MODEL_ARGS
        value: ""
      - name: HOME
        value: /home
      - name: VLLM_LOGGING_LEVEL
        value: INFO
      - name: HF_HUB_CACHE
        value: /models
      image: vllm/vllm-openai:v0.34.0
      imagePullPolicy: IfNotPresent
      lifecycle:
        preStop:
          exec:
            command:
            - /bin/sleep
            - "15"
      name: main
      ports:
      - containerPort: 8000
        protocol: TCP
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          add:
          - IPC_LOCK
          - SYS_RAWIO
          - NET_RAW
          drop:
          - ALL
        readOnlyRootFilesystem: false
        runAsNonRoot: true
        runAsUser: 2000
        seccompProfile:
          type: RuntimeDefault
      terminationMessagePath: /dev/termination-log
      terminationMessagePolicy: FallbackToLogsOnError
      volumeMounts:
      - mountPath: /home
        name: home
      - mountPath: /tmp
        name: tmp-dir
      - mountPath: /dev/shm
        name: dshm
      - mountPath: /models
        name: model-cache
      - mountPath: /var/run/kserve/tls
        name: tls-certs
        readOnly: true
    terminationGracePeriodSeconds: 60
    volumes:
    - emptyDir: {}
      name: home
    - emptyDir: {}
      name: tmp-dir
    - emptyDir:
        medium: Memory
        sizeLimit: 8Gi
      name: dshm
    - emptyDir: {}
      name: model-cache
    - name: tls-certs
      secret:
        secretName: '{{ ChildName .ObjectMeta.Name `-kserve-self-signed-certs` }}'
---
apiVersion: serving.kserve.io/v1alpha2
kind: LLMInferenceServiceConfig
metadata:
  name: kserve-config-sglang-template
  namespace: kserve
spec:
  template:
    containers:
    - command:
      - /bin/bash
      - -c
      - |-
        args=(
          python3 -m sglang.launch_server
          --model-path /mnt/models
          --served-model-name "{{ .Spec.Model.Name }}"
          --port 8000
          --host 0.0.0.0
          {{- if and .Spec.Parallelism .Spec.Parallelism.Tensor }} --tp {{ .Spec.Parallelism.Tensor }}{{- end }}
        )
        exec "${args[@]}" "$@"
      - --
      env:
      - name: HOME
        value: /home
      - name: HF_HUB_CACHE
        value: /models
      imagePullPolicy: IfNotPresent
      livenessProbe:
        failureThreshold: 3
        httpGet:
          path: /health
          port: 8000
          scheme: HTTP
        periodSeconds: 10
        timeoutSeconds: 10
      name: main
      ports:
      - containerPort: 8000
        protocol: TCP
      readinessProbe:
        failureThreshold: 60
        httpGet:
          path: /health
          port: 8000
          scheme: HTTP
        periodSeconds: 10
        timeoutSeconds: 5
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop:
          - ALL
        readOnlyRootFilesystem: true
        seccompProfile:
          type: RuntimeDefault
      startupProbe:
        failureThreshold: 60
        httpGet:
          path: /health
          port: 8000
          scheme: HTTP
        periodSeconds: 10
        timeoutSeconds: 10
      terminationMessagePath: /dev/termination-log
      terminationMessagePolicy: FallbackToLogsOnError
      volumeMounts:
      - mountPath: /home
        name: home
      - mountPath: /tmp
        name: tmp-dir
      - mountPath: /dev/shm
        name: dshm
      - mountPath: /models
        name: model-cache
    terminationGracePeriodSeconds: 30
    volumes:
    - emptyDir: {}
      name: home
    - emptyDir:
        medium: Memory
        sizeLimit: 1Gi
      name: dshm
    - emptyDir: {}
      name: model-cache
    - emptyDir: {}
      name: tmp-dir
KSERVE_LLMISVCCONFIG_MANIFEST_EOF
}

create_kserve_runtime_manifests() {
    get_kserve_runtime_manifests | kubectl apply --server-side -f -
}

create_kserve_llmisvcconfig_manifests() {
    get_kserve_llmisvcconfig_manifests | kubectl apply --server-side -f -
}

get_kserve_crd_manifest() {
    cat <<'KSERVE_CRD_MANIFEST_EOF'
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  annotations:
    controller-gen.kubebuilder.io/version: v0.21.0
  name: localmodelcaches.serving.kserve.io
spec:
  group: serving.kserve.io
  names:
    kind: LocalModelCache
    listKind: LocalModelCacheList
    plural: localmodelcaches
    singular: localmodelcache
  scope: Cluster
  versions:
  - name: v1alpha1
    schema:
      openAPIV3Schema:
        properties:
          apiVersion:
            type: string
          kind:
            type: string
          metadata:
            type: object
          spec:
            properties:
              imagePullSecrets:
                items:
                  properties:
                    name:
                      default: ""
                      type: string
                  type: object
                  x-kubernetes-map-type: atomic
                maxItems: 1
                type: array
                x-kubernetes-list-map-keys:
                - name
                x-kubernetes-list-type: map
                x-kubernetes-validations:
                - message: imagePullSecrets.name must be non-empty
                  rule: self.all(s, s.name != '')
              modelSize:
                anyOf:
                - type: integer
                - type: string
                pattern: ^(\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))(([KMGTPE]i)|[numkMGTPE]|([eE](\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))))?$
                x-kubernetes-int-or-string: true
              nodeGroups:
                items:
                  type: string
                minItems: 1
                type: array
              serviceAccountName:
                type: string
              sourceModelUri:
                type: string
                x-kubernetes-validations:
                - message: StorageUri is immutable
                  rule: self == oldSelf
              storage:
                properties:
                  key:
                    type: string
                  parameters:
                    additionalProperties:
                      type: string
                    type: object
                type: object
            required:
            - modelSize
            - nodeGroups
            - sourceModelUri
            type: object
          status:
            properties:
              conditions:
                items:
                  properties:
                    lastTransitionTime:
                      format: date-time
                      type: string
                    message:
                      maxLength: 32768
                      type: string
                    observedGeneration:
                      format: int64
                      minimum: 0
                      type: integer
                    reason:
                      maxLength: 1024
                      minLength: 1
                      pattern: ^[A-Za-z]([A-Za-z0-9_,:]*[A-Za-z0-9_])?$
                      type: string
                    status:
                      enum:
                      - "True"
                      - "False"
                      - Unknown
                      type: string
                    type:
                      maxLength: 316
                      pattern: ^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?(([A-Za-z0-9][-A-Za-z0-9_.]*)?[A-Za-z0-9])$
                      type: string
                  required:
                  - lastTransitionTime
                  - message
                  - reason
                  - status
                  - type
                  type: object
                type: array
                x-kubernetes-list-map-keys:
                - type
                x-kubernetes-list-type: map
              copies:
                properties:
                  available:
                    type: integer
                  failed:
                    type: integer
                  total:
                    type: integer
                type: object
              inferenceServices:
                items:
                  properties:
                    name:
                      type: string
                    namespace:
                      type: string
                  type: object
                type: array
              llmInferenceServices:
                items:
                  properties:
                    name:
                      type: string
                    namespace:
                      type: string
                  type: object
                type: array
              nodeStatus:
                additionalProperties:
                  enum:
                  - ""
                  - NodeNotReady
                  - NodeDownloadPending
                  - NodeDownloading
                  - NodeDownloaded
                  - NodeDownloadError
                  type: string
                type: object
              sharedPVCImport:
                properties:
                  completionTime:
                    format: date-time
                    type: string
                  pvcUID:
                    type: string
                required:
                - pvcUID
                type: object
            type: object
        type: object
    served: true
    storage: true
    subresources:
      status: {}
---
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  annotations:
    controller-gen.kubebuilder.io/version: v0.21.0
  name: localmodelnamespacecaches.serving.kserve.io
spec:
  group: serving.kserve.io
  names:
    kind: LocalModelNamespaceCache
    listKind: LocalModelNamespaceCacheList
    plural: localmodelnamespacecaches
    singular: localmodelnamespacecache
  scope: Namespaced
  versions:
  - name: v1alpha1
    schema:
      openAPIV3Schema:
        properties:
          apiVersion:
            type: string
          kind:
            type: string
          metadata:
            type: object
          spec:
            properties:
              imagePullSecrets:
                items:
                  properties:
                    name:
                      default: ""
                      type: string
                  type: object
                  x-kubernetes-map-type: atomic
                maxItems: 1
                type: array
                x-kubernetes-list-map-keys:
                - name
                x-kubernetes-list-type: map
                x-kubernetes-validations:
                - message: imagePullSecrets.name must be non-empty
                  rule: self.all(s, s.name != '')
              modelSize:
                anyOf:
                - type: integer
                - type: string
                pattern: ^(\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))(([KMGTPE]i)|[numkMGTPE]|([eE](\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))))?$
                x-kubernetes-int-or-string: true
              nodeGroups:
                items:
                  type: string
                minItems: 1
                type: array
              pvcRef:
                maxLength: 253
                minLength: 1
                pattern: ^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$
                type: string
                x-kubernetes-validations:
                - message: pvcRef is immutable
                  rule: self == oldSelf
              serviceAccountName:
                type: string
              sourceModelUri:
                type: string
                x-kubernetes-validations:
                - message: StorageUri is immutable
                  rule: self == oldSelf
              storage:
                properties:
                  key:
                    type: string
                  parameters:
                    additionalProperties:
                      type: string
                    type: object
                type: object
            required:
            - modelSize
            - sourceModelUri
            type: object
            x-kubernetes-validations:
            - message: nodeGroups and pvcRef are mutually exclusive
              rule: '!(has(self.nodeGroups) && has(self.pvcRef))'
            - message: one of nodeGroups or pvcRef must be set
              rule: has(self.nodeGroups) || has(self.pvcRef)
            - message: storage mode is immutable
              rule: has(self.pvcRef) == has(oldSelf.pvcRef)
          status:
            properties:
              conditions:
                items:
                  properties:
                    lastTransitionTime:
                      format: date-time
                      type: string
                    message:
                      maxLength: 32768
                      type: string
                    observedGeneration:
                      format: int64
                      minimum: 0
                      type: integer
                    reason:
                      maxLength: 1024
                      minLength: 1
                      pattern: ^[A-Za-z]([A-Za-z0-9_,:]*[A-Za-z0-9_])?$
                      type: string
                    status:
                      enum:
                      - "True"
                      - "False"
                      - Unknown
                      type: string
                    type:
                      maxLength: 316
                      pattern: ^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?(([A-Za-z0-9][-A-Za-z0-9_.]*)?[A-Za-z0-9])$
                      type: string
                  required:
                  - lastTransitionTime
                  - message
                  - reason
                  - status
                  - type
                  type: object
                type: array
                x-kubernetes-list-map-keys:
                - type
                x-kubernetes-list-type: map
              copies:
                properties:
                  available:
                    type: integer
                  failed:
                    type: integer
                  total:
                    type: integer
                type: object
              inferenceServices:
                items:
                  properties:
                    name:
                      type: string
                    namespace:
                      type: string
                  type: object
                type: array
              llmInferenceServices:
                items:
                  properties:
                    name:
                      type: string
                    namespace:
                      type: string
                  type: object
                type: array
              nodeStatus:
                additionalProperties:
                  enum:
                  - ""
                  - NodeNotReady
                  - NodeDownloadPending
                  - NodeDownloading
                  - NodeDownloaded
                  - NodeDownloadError
                  type: string
                type: object
              sharedPVCImport:
                properties:
                  completionTime:
                    format: date-time
                    type: string
                  pvcUID:
                    type: string
                required:
                - pvcUID
                type: object
            type: object
        type: object
    served: true
    storage: true
    subresources:
      status: {}
---
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  annotations:
    controller-gen.kubebuilder.io/version: v0.21.0
  name: localmodelnodegroups.serving.kserve.io
spec:
  group: serving.kserve.io
  names:
    kind: LocalModelNodeGroup
    listKind: LocalModelNodeGroupList
    plural: localmodelnodegroups
    singular: localmodelnodegroup
  scope: Cluster
  versions:
  - name: v1alpha1
    schema:
      openAPIV3Schema:
        properties:
          apiVersion:
            type: string
          kind:
            type: string
          metadata:
            type: object
          spec:
            properties:
              persistentVolumeClaimSpec:
                properties:
                  accessModes:
                    items:
                      type: string
                    type: array
                    x-kubernetes-list-type: atomic
                  dataSource:
                    properties:
                      apiGroup:
                        type: string
                      kind:
                        type: string
                      name:
                        type: string
                    required:
                    - kind
                    - name
                    type: object
                    x-kubernetes-map-type: atomic
                  dataSourceRef:
                    properties:
                      apiGroup:
                        type: string
                      kind:
                        type: string
                      name:
                        type: string
                      namespace:
                        type: string
                    required:
                    - kind
                    - name
                    type: object
                  resources:
                    properties:
                      limits:
                        additionalProperties:
                          anyOf:
                          - type: integer
                          - type: string
                          pattern: ^(\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))(([KMGTPE]i)|[numkMGTPE]|([eE](\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))))?$
                          x-kubernetes-int-or-string: true
                        type: object
                      requests:
                        additionalProperties:
                          anyOf:
                          - type: integer
                          - type: string
                          pattern: ^(\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))(([KMGTPE]i)|[numkMGTPE]|([eE](\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))))?$
                          x-kubernetes-int-or-string: true
                        type: object
                    type: object
                  selector:
                    properties:
                      matchExpressions:
                        items:
                          properties:
                            key:
                              type: string
                            operator:
                              type: string
                            values:
                              items:
                                type: string
                              type: array
                              x-kubernetes-list-type: atomic
                          required:
                          - key
                          - operator
                          type: object
                        type: array
                        x-kubernetes-list-type: atomic
                      matchLabels:
                        additionalProperties:
                          type: string
                        type: object
                    type: object
                    x-kubernetes-map-type: atomic
                  storageClassName:
                    type: string
                  volumeAttributesClassName:
                    type: string
                  volumeMode:
                    type: string
                  volumeName:
                    type: string
                type: object
              persistentVolumeSpec:
                properties:
                  accessModes:
                    items:
                      type: string
                    type: array
                    x-kubernetes-list-type: atomic
                  awsElasticBlockStore:
                    properties:
                      fsType:
                        type: string
                      partition:
                        format: int32
                        type: integer
                      readOnly:
                        type: boolean
                      volumeID:
                        type: string
                    required:
                    - volumeID
                    type: object
                  azureDisk:
                    properties:
                      cachingMode:
                        type: string
                      diskName:
                        type: string
                      diskURI:
                        type: string
                      fsType:
                        default: ext4
                        type: string
                      kind:
                        type: string
                      readOnly:
                        default: false
                        type: boolean
                    required:
                    - diskName
                    - diskURI
                    type: object
                  azureFile:
                    properties:
                      readOnly:
                        type: boolean
                      secretName:
                        type: string
                      secretNamespace:
                        type: string
                      shareName:
                        type: string
                    required:
                    - secretName
                    - shareName
                    type: object
                  capacity:
                    additionalProperties:
                      anyOf:
                      - type: integer
                      - type: string
                      pattern: ^(\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))(([KMGTPE]i)|[numkMGTPE]|([eE](\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))))?$
                      x-kubernetes-int-or-string: true
                    type: object
                  cephfs:
                    properties:
                      monitors:
                        items:
                          type: string
                        type: array
                        x-kubernetes-list-type: atomic
                      path:
                        type: string
                      readOnly:
                        type: boolean
                      secretFile:
                        type: string
                      secretRef:
                        properties:
                          name:
                            type: string
                          namespace:
                            type: string
                        type: object
                        x-kubernetes-map-type: atomic
                      user:
                        type: string
                    required:
                    - monitors
                    type: object
                  cinder:
                    properties:
                      fsType:
                        type: string
                      readOnly:
                        type: boolean
                      secretRef:
                        properties:
                          name:
                            type: string
                          namespace:
                            type: string
                        type: object
                        x-kubernetes-map-type: atomic
                      volumeID:
                        type: string
                    required:
                    - volumeID
                    type: object
                  claimRef:
                    properties:
                      apiVersion:
                        type: string
                      fieldPath:
                        type: string
                      kind:
                        type: string
                      name:
                        type: string
                      namespace:
                        type: string
                      resourceVersion:
                        type: string
                      uid:
                        type: string
                    type: object
                    x-kubernetes-map-type: granular
                  csi:
                    properties:
                      controllerExpandSecretRef:
                        properties:
                          name:
                            type: string
                          namespace:
                            type: string
                        type: object
                        x-kubernetes-map-type: atomic
                      controllerPublishSecretRef:
                        properties:
                          name:
                            type: string
                          namespace:
                            type: string
                        type: object
                        x-kubernetes-map-type: atomic
                      driver:
                        type: string
                      fsType:
                        type: string
                      nodeExpandSecretRef:
                        properties:
                          name:
                            type: string
                          namespace:
                            type: string
                        type: object
                        x-kubernetes-map-type: atomic
                      nodePublishSecretRef:
                        properties:
                          name:
                            type: string
                          namespace:
                            type: string
                        type: object
                        x-kubernetes-map-type: atomic
                      nodeStageSecretRef:
                        properties:
                          name:
                            type: string
                          namespace:
                            type: string
                        type: object
                        x-kubernetes-map-type: atomic
                      readOnly:
                        type: boolean
                      volumeAttributes:
                        additionalProperties:
                          type: string
                        type: object
                      volumeHandle:
                        type: string
                    required:
                    - driver
                    - volumeHandle
                    type: object
                  fc:
                    properties:
                      fsType:
                        type: string
                      lun:
                        format: int32
                        type: integer
                      readOnly:
                        type: boolean
                      targetWWNs:
                        items:
                          type: string
                        type: array
                        x-kubernetes-list-type: atomic
                      wwids:
                        items:
                          type: string
                        type: array
                        x-kubernetes-list-type: atomic
                    type: object
                  flexVolume:
                    properties:
                      driver:
                        type: string
                      fsType:
                        type: string
                      options:
                        additionalProperties:
                          type: string
                        type: object
                      readOnly:
                        type: boolean
                      secretRef:
                        properties:
                          name:
                            type: string
                          namespace:
                            type: string
                        type: object
                        x-kubernetes-map-type: atomic
                    required:
                    - driver
                    type: object
                  flocker:
                    properties:
                      datasetName:
                        type: string
                      datasetUUID:
                        type: string
                    type: object
                  gcePersistentDisk:
                    properties:
                      fsType:
                        type: string
                      partition:
                        format: int32
                        type: integer
                      pdName:
                        type: string
                      readOnly:
                        type: boolean
                    required:
                    - pdName
                    type: object
                  glusterfs:
                    properties:
                      endpoints:
                        type: string
                      endpointsNamespace:
                        type: string
                      path:
                        type: string
                      readOnly:
                        type: boolean
                    required:
                    - endpoints
                    - path
                    type: object
                  hostPath:
                    properties:
                      path:
                        type: string
                      type:
                        type: string
                    required:
                    - path
                    type: object
                  iscsi:
                    properties:
                      chapAuthDiscovery:
                        type: boolean
                      chapAuthSession:
                        type: boolean
                      fsType:
                        type: string
                      initiatorName:
                        type: string
                      iqn:
                        type: string
                      iscsiInterface:
                        default: default
                        type: string
                      lun:
                        format: int32
                        type: integer
                      portals:
                        items:
                          type: string
                        type: array
                        x-kubernetes-list-type: atomic
                      readOnly:
                        type: boolean
                      secretRef:
                        properties:
                          name:
                            type: string
                          namespace:
                            type: string
                        type: object
                        x-kubernetes-map-type: atomic
                      targetPortal:
                        type: string
                    required:
                    - iqn
                    - lun
                    - targetPortal
                    type: object
                  local:
                    properties:
                      fsType:
                        type: string
                      path:
                        type: string
                    required:
                    - path
                    type: object
                  mountOptions:
                    items:
                      type: string
                    type: array
                    x-kubernetes-list-type: atomic
                  nfs:
                    properties:
                      path:
                        type: string
                      readOnly:
                        type: boolean
                      server:
                        type: string
                    required:
                    - path
                    - server
                    type: object
                  nodeAffinity:
                    properties:
                      required:
                        properties:
                          nodeSelectorTerms:
                            items:
                              properties:
                                matchExpressions:
                                  items:
                                    properties:
                                      key:
                                        type: string
                                      operator:
                                        type: string
                                      values:
                                        items:
                                          type: string
                                        type: array
                                        x-kubernetes-list-type: atomic
                                    required:
                                    - key
                                    - operator
                                    type: object
                                  type: array
                                  x-kubernetes-list-type: atomic
                                matchFields:
                                  items:
                                    properties:
                                      key:
                                        type: string
                                      operator:
                                        type: string
                                      values:
                                        items:
                                          type: string
                                        type: array
                                        x-kubernetes-list-type: atomic
                                    required:
                                    - key
                                    - operator
                                    type: object
                                  type: array
                                  x-kubernetes-list-type: atomic
                              type: object
                              x-kubernetes-map-type: atomic
                            type: array
                            x-kubernetes-list-type: atomic
                        required:
                        - nodeSelectorTerms
                        type: object
                        x-kubernetes-map-type: atomic
                    type: object
                  persistentVolumeReclaimPolicy:
                    type: string
                  photonPersistentDisk:
                    properties:
                      fsType:
                        type: string
                      pdID:
                        type: string
                    required:
                    - pdID
                    type: object
                  portworxVolume:
                    properties:
                      fsType:
                        type: string
                      readOnly:
                        type: boolean
                      volumeID:
                        type: string
                    required:
                    - volumeID
                    type: object
                  quobyte:
                    properties:
                      group:
                        type: string
                      readOnly:
                        type: boolean
                      registry:
                        type: string
                      tenant:
                        type: string
                      user:
                        type: string
                      volume:
                        type: string
                    required:
                    - registry
                    - volume
                    type: object
                  rbd:
                    properties:
                      fsType:
                        type: string
                      image:
                        type: string
                      keyring:
                        default: /etc/ceph/keyring
                        type: string
                      monitors:
                        items:
                          type: string
                        type: array
                        x-kubernetes-list-type: atomic
                      pool:
                        default: rbd
                        type: string
                      readOnly:
                        type: boolean
                      secretRef:
                        properties:
                          name:
                            type: string
                          namespace:
                            type: string
                        type: object
                        x-kubernetes-map-type: atomic
                      user:
                        default: admin
                        type: string
                    required:
                    - image
                    - monitors
                    type: object
                  scaleIO:
                    properties:
                      fsType:
                        default: xfs
                        type: string
                      gateway:
                        type: string
                      protectionDomain:
                        type: string
                      readOnly:
                        type: boolean
                      secretRef:
                        properties:
                          name:
                            type: string
                          namespace:
                            type: string
                        type: object
                        x-kubernetes-map-type: atomic
                      sslEnabled:
                        type: boolean
                      storageMode:
                        default: ThinProvisioned
                        type: string
                      storagePool:
                        type: string
                      system:
                        type: string
                      volumeName:
                        type: string
                    required:
                    - gateway
                    - secretRef
                    - system
                    type: object
                  storageClassName:
                    type: string
                  storageos:
                    properties:
                      fsType:
                        type: string
                      readOnly:
                        type: boolean
                      secretRef:
                        properties:
                          apiVersion:
                            type: string
                          fieldPath:
                            type: string
                          kind:
                            type: string
                          name:
                            type: string
                          namespace:
                            type: string
                          resourceVersion:
                            type: string
                          uid:
                            type: string
                        type: object
                        x-kubernetes-map-type: atomic
                      volumeName:
                        type: string
                      volumeNamespace:
                        type: string
                    type: object
                  volumeAttributesClassName:
                    type: string
                  volumeMode:
                    type: string
                  vsphereVolume:
                    properties:
                      fsType:
                        type: string
                      storagePolicyID:
                        type: string
                      storagePolicyName:
                        type: string
                      volumePath:
                        type: string
                    required:
                    - volumePath
                    type: object
                type: object
              storageLimit:
                anyOf:
                - type: integer
                - type: string
                pattern: ^(\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))(([KMGTPE]i)|[numkMGTPE]|([eE](\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))))?$
                x-kubernetes-int-or-string: true
            required:
            - persistentVolumeClaimSpec
            - persistentVolumeSpec
            - storageLimit
            type: object
          status:
            properties:
              available:
                anyOf:
                - type: integer
                - type: string
                pattern: ^(\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))(([KMGTPE]i)|[numkMGTPE]|([eE](\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))))?$
                x-kubernetes-int-or-string: true
              used:
                anyOf:
                - type: integer
                - type: string
                pattern: ^(\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))(([KMGTPE]i)|[numkMGTPE]|([eE](\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))))?$
                x-kubernetes-int-or-string: true
            type: object
        type: object
    served: true
    storage: true
---
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  annotations:
    controller-gen.kubebuilder.io/version: v0.21.0
  name: localmodelnodes.serving.kserve.io
spec:
  group: serving.kserve.io
  names:
    kind: LocalModelNode
    listKind: LocalModelNodeList
    plural: localmodelnodes
    singular: localmodelnode
  scope: Cluster
  versions:
  - name: v1alpha1
    schema:
      openAPIV3Schema:
        properties:
          apiVersion:
            type: string
          kind:
            type: string
          metadata:
            type: object
          spec:
            properties:
              localModels:
                items:
                  properties:
                    imagePullSecrets:
                      items:
                        properties:
                          name:
                            default: ""
                            type: string
                        type: object
                        x-kubernetes-map-type: atomic
                      maxItems: 1
                      type: array
                      x-kubernetes-list-map-keys:
                      - name
                      x-kubernetes-list-type: map
                    modelName:
                      type: string
                    namespace:
                      type: string
                    nodeGroup:
                      type: string
                    serviceAccountName:
                      type: string
                    sourceModelUri:
                      type: string
                    storage:
                      properties:
                        key:
                          type: string
                        parameters:
                          additionalProperties:
                            type: string
                          type: object
                      type: object
                  required:
                  - modelName
                  - sourceModelUri
                  type: object
                type: array
            required:
            - localModels
            type: object
          status:
            properties:
              modelStatus:
                additionalProperties:
                  enum:
                  - ""
                  - ModelDownloadPending
                  - ModelDownloading
                  - ModelDownloaded
                  - ModelDownloadError
                  type: string
                type: object
            type: object
        type: object
    served: true
    storage: true
    subresources:
      status: {}
KSERVE_CRD_MANIFEST_EOF
}

get_kserve_core_manifest() {
    cat <<'KSERVE_CORE_MANIFEST_EOF'
apiVersion: v1
kind: ServiceAccount
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
  name: kserve-kernelcachenode-agent
  namespace: kserve
---
apiVersion: v1
kind: ServiceAccount
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/instance: kserve-localmodel-controller-manager
    app.kubernetes.io/managed-by: kserve-localmodel-controller-manager
    app.kubernetes.io/name: kserve
  name: kserve-localmodel-controller-manager
  namespace: kserve
---
apiVersion: v1
kind: ServiceAccount
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/instance: kserve-localmodelnode-agent
    app.kubernetes.io/managed-by: kserve-localmodelnode-agent
    app.kubernetes.io/name: kserve
  name: kserve-localmodelnode-agent
  namespace: kserve
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
  name: kserve-kernelcache-nodegroup-manager
rules:
- apiGroups:
  - ""
  resources:
  - configmaps
  - nodes
  - pods
  verbs:
  - get
  - list
  - watch
- apiGroups:
  - ""
  resources:
  - namespaces
  verbs:
  - get
- apiGroups:
  - ""
  resources:
  - secrets
  verbs:
  - create
  - delete
  - get
  - update
- apiGroups:
  - ""
  resources:
  - serviceaccounts
  verbs:
  - create
  - delete
  - get
  - list
  - patch
  - watch
- apiGroups:
  - apps
  resourceNames:
  - kserve-kernelcachenode-agent
  resources:
  - daemonsets
  verbs:
  - get
  - patch
- apiGroups:
  - apps
  resources:
  - deployments
  - replicasets
  verbs:
  - get
- apiGroups:
  - batch
  resources:
  - jobs
  verbs:
  - create
  - get
  - list
  - watch
- apiGroups:
  - rbac.authorization.k8s.io
  resourceNames:
  - kserve-kernelcache-token-requester
  resources:
  - clusterroles
  verbs:
  - bind
- apiGroups:
  - rbac.authorization.k8s.io
  resources:
  - rolebindings
  verbs:
  - create
  - delete
  - get
  - list
  - patch
  - watch
- apiGroups:
  - rbac.authorization.k8s.io
  resources:
  - roles
  verbs:
  - create
  - delete
  - get
  - patch
  - update
- apiGroups:
  - serving.kserve.io
  resources:
  - kernelcachecaptures
  - kernelcachenodes
  verbs:
  - create
  - delete
  - get
  - list
  - watch
- apiGroups:
  - serving.kserve.io
  resources:
  - kernelcachecaptures/status
  - kernelcaches/status
  verbs:
  - get
  - patch
  - update
- apiGroups:
  - serving.kserve.io
  resources:
  - kernelcachenodegroups
  verbs:
  - get
  - list
  - watch
- apiGroups:
  - serving.kserve.io
  resources:
  - kernelcaches
  verbs:
  - create
  - get
  - list
  - watch
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
  name: kserve-kernelcache-token-requester
rules:
- apiGroups:
  - ""
  resources:
  - serviceaccounts/token
  verbs:
  - create
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
  name: kserve-kernelcachenode-agent-role
rules:
- apiGroups:
  - ""
  resources:
  - configmaps
  - nodes
  - pods
  verbs:
  - get
  - list
  - watch
- apiGroups:
  - batch
  resources:
  - jobs
  verbs:
  - get
  - list
  - watch
- apiGroups:
  - serving.kserve.io
  resources:
  - kernelcachenodegroups
  - kernelcachenodes
  - kernelcaches
  verbs:
  - get
  - list
  - watch
- apiGroups:
  - serving.kserve.io
  resources:
  - kernelcachenodes/status
  verbs:
  - get
  - patch
  - update
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
  name: kserve-localmodel-manager-role
rules:
- apiGroups:
  - ""
  resources:
  - configmaps
  verbs:
  - get
- apiGroups:
  - ""
  resources:
  - nodes
  - secrets
  - serviceaccounts
  verbs:
  - get
  - list
  - watch
- apiGroups:
  - ""
  resources:
  - nodes/status
  verbs:
  - get
  - watch
- apiGroups:
  - ""
  resources:
  - persistentvolumeclaims
  - persistentvolumes
  verbs:
  - create
  - delete
  - get
  - list
  - patch
  - update
  - watch
- apiGroups:
  - ""
  resources:
  - pods
  verbs:
  - get
  - list
- apiGroups:
  - authentication.k8s.io
  resources:
  - tokenreviews
  verbs:
  - create
- apiGroups:
  - authorization.k8s.io
  resources:
  - subjectaccessreviews
  verbs:
  - create
- apiGroups:
  - batch
  resources:
  - jobs
  verbs:
  - create
  - delete
  - get
  - list
  - patch
  - update
  - watch
- apiGroups:
  - batch
  resources:
  - jobs/status
  verbs:
  - get
- apiGroups:
  - serving.kserve.io
  resources:
  - clusterstoragecontainers
  - llminferenceservices
  - localmodelnodegroups
  verbs:
  - get
  - list
  - watch
- apiGroups:
  - serving.kserve.io
  resources:
  - inferenceservices
  verbs:
  - get
  - list
  - patch
  - watch
- apiGroups:
  - serving.kserve.io
  resources:
  - localmodelcaches
  - localmodelnamespacecaches
  - localmodelnodes
  verbs:
  - create
  - delete
  - get
  - list
  - patch
  - update
  - watch
- apiGroups:
  - serving.kserve.io
  resources:
  - localmodelcaches/status
  - localmodelnamespacecaches/status
  verbs:
  - get
  - patch
  - update
- apiGroups:
  - serving.kserve.io
  resources:
  - localmodelnodes/status
  verbs:
  - get
  - watch
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
  name: kserve-localmodelnode-agent-role
rules:
- apiGroups:
  - ""
  resources:
  - configmaps
  verbs:
  - get
- apiGroups:
  - ""
  resources:
  - nodes
  - secrets
  - serviceaccounts
  verbs:
  - get
  - list
  - watch
- apiGroups:
  - ""
  resources:
  - nodes/status
  verbs:
  - get
  - watch
- apiGroups:
  - authentication.k8s.io
  resources:
  - tokenreviews
  verbs:
  - create
- apiGroups:
  - authorization.k8s.io
  resources:
  - subjectaccessreviews
  verbs:
  - create
- apiGroups:
  - batch
  resources:
  - jobs
  verbs:
  - create
  - delete
  - get
  - list
  - patch
  - update
  - watch
- apiGroups:
  - batch
  resources:
  - jobs/status
  verbs:
  - get
- apiGroups:
  - serving.kserve.io
  resources:
  - clusterstoragecontainers
  - localmodelnodegroups
  verbs:
  - get
  - list
  - watch
- apiGroups:
  - serving.kserve.io
  resources:
  - localmodelnodes
  verbs:
  - create
  - delete
  - get
  - list
  - patch
  - update
  - watch
- apiGroups:
  - serving.kserve.io
  resources:
  - localmodelnodes/status
  verbs:
  - get
  - patch
  - update
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
  name: kserve-localmodel-leader-election-rolebinding
  namespace: kserve
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: kserve-leader-election-role
subjects:
- kind: ServiceAccount
  name: kserve-localmodel-controller-manager
  namespace: kserve
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
  name: kserve-kernelcache-nodegroup-manager
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: kserve-kernelcache-nodegroup-manager
subjects:
- kind: ServiceAccount
  name: kserve-localmodel-controller-manager
  namespace: kserve
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
  name: kserve-kernelcachenode-agent-rolebinding
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: kserve-kernelcachenode-agent-role
subjects:
- kind: ServiceAccount
  name: kserve-kernelcachenode-agent
  namespace: kserve
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
  name: kserve-localmodel-manager-rolebinding
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: kserve-localmodel-manager-role
subjects:
- kind: ServiceAccount
  name: kserve-localmodel-controller-manager
  namespace: kserve
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
  name: kserve-localmodelnode-agent-rolebinding
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: kserve-localmodelnode-agent-role
subjects:
- kind: ServiceAccount
  name: kserve-localmodelnode-agent
  namespace: kserve
---
apiVersion: v1
kind: Service
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
  name: localmodel-webhook-server-service
  namespace: kserve
spec:
  ports:
  - port: 443
    targetPort: webhook-server
  selector:
    control-plane: kserve-localmodel-controller-manager
---
apiVersion: apps/v1
kind: Deployment
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
    control-plane: kserve-localmodel-controller-manager
    controller-tools.k8s.io: "1.0"
  name: kserve-localmodel-controller-manager
  namespace: kserve
spec:
  selector:
    matchLabels:
      control-plane: kserve-localmodel-controller-manager
      controller-tools.k8s.io: "1.0"
  template:
    metadata:
      annotations:
        kubectl.kubernetes.io/default-container: manager
      labels:
        app.kubernetes.io/name: kserve-localmodel-controller-manager
        control-plane: kserve-localmodel-controller-manager
        controller-tools.k8s.io: "1.0"
    spec:
      containers:
      - command:
        - /manager
        env:
        - name: POD_NAMESPACE
          valueFrom:
            fieldRef:
              fieldPath: metadata.namespace
        image: kserve/kserve-localmodel-controller:latest
        imagePullPolicy: Always
        livenessProbe:
          failureThreshold: 5
          httpGet:
            path: /healthz
            port: 8081
          initialDelaySeconds: 30
          timeoutSeconds: 5
        name: manager
        ports:
        - containerPort: 9443
          name: webhook-server
          protocol: TCP
        readinessProbe:
          failureThreshold: 5
          httpGet:
            path: /readyz
            port: 8081
          initialDelaySeconds: 30
          periodSeconds: 5
          timeoutSeconds: 5
        resources:
          limits:
            cpu: 100m
            memory: 300Mi
          requests:
            cpu: 100m
            memory: 200Mi
        securityContext:
          allowPrivilegeEscalation: false
          capabilities:
            drop:
            - ALL
          privileged: false
          readOnlyRootFilesystem: true
          runAsNonRoot: true
        volumeMounts:
        - mountPath: /tmp/k8s-webhook-server/serving-certs
          name: cert
          readOnly: true
      securityContext:
        runAsNonRoot: true
        seccompProfile:
          type: RuntimeDefault
      serviceAccountName: kserve-localmodel-controller-manager
      terminationGracePeriodSeconds: 10
      volumes:
      - name: cert
        secret:
          defaultMode: 420
          secretName: localmodel-webhook-server-cert
---
apiVersion: apps/v1
kind: DaemonSet
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
    control-plane: kserve-kernelcachenode-agent
  name: kserve-kernelcachenode-agent
  namespace: kserve
spec:
  selector:
    matchLabels:
      control-plane: kserve-kernelcachenode-agent
  template:
    metadata:
      annotations:
        kubectl.kubernetes.io/default-container: manager
      labels:
        app.kubernetes.io/name: kserve-kernelcachenode-agent
        control-plane: kserve-kernelcachenode-agent
    spec:
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
            - matchExpressions:
              - key: serving.kserve.io/kernelcache-agent
                operator: In
                values:
                - disabled
      containers:
      - command:
        - /manager
        env:
        - name: POD_NAMESPACE
          valueFrom:
            fieldRef:
              fieldPath: metadata.namespace
        - name: NODE_NAME
          valueFrom:
            fieldRef:
              fieldPath: spec.nodeName
        image: kserve/kserve-kernelcachenode-agent:latest
        imagePullPolicy: IfNotPresent
        livenessProbe:
          httpGet:
            path: /healthz
            port: 8081
          initialDelaySeconds: 15
          periodSeconds: 10
        name: manager
        readinessProbe:
          httpGet:
            path: /readyz
            port: 8081
          initialDelaySeconds: 5
          periodSeconds: 5
        resources:
          limits:
            cpu: 100m
            memory: 356Mi
          requests:
            cpu: 10m
            memory: 128Mi
        securityContext:
          allowPrivilegeEscalation: false
          capabilities:
            drop:
            - ALL
          privileged: false
          readOnlyRootFilesystem: true
          runAsNonRoot: true
      securityContext:
        runAsNonRoot: true
        seccompProfile:
          type: RuntimeDefault
      serviceAccountName: kserve-kernelcachenode-agent
      terminationGracePeriodSeconds: 10
---
apiVersion: apps/v1
kind: DaemonSet
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
    control-plane: kserve-localmodelnode-agent
    controller-tools.k8s.io: "1.0"
  name: kserve-localmodelnode-agent
  namespace: kserve
spec:
  selector:
    matchLabels:
      control-plane: kserve-localmodelnode-agent
      controller-tools.k8s.io: "1.0"
  template:
    metadata:
      annotations:
        kubectl.kubernetes.io/default-container: manager
      labels:
        app.kubernetes.io/name: kserve-localmodelnode-agent
        control-plane: kserve-localmodelnode-agent
        controller-tools.k8s.io: "1.0"
    spec:
      containers:
      - command:
        - /manager
        env:
        - name: POD_NAMESPACE
          valueFrom:
            fieldRef:
              fieldPath: metadata.namespace
        - name: NODE_NAME
          valueFrom:
            fieldRef:
              fieldPath: spec.nodeName
        image: kserve/kserve-localmodelnode-agent:latest
        imagePullPolicy: Always
        name: manager
        resources:
          limits:
            cpu: 100m
            memory: 300Mi
          requests:
            cpu: 100m
            memory: 200Mi
        securityContext:
          allowPrivilegeEscalation: false
          capabilities:
            drop:
            - ALL
          privileged: false
          readOnlyRootFilesystem: true
          runAsNonRoot: true
        volumeMounts:
        - mountPath: /mnt/models
          name: models
          readOnly: false
      nodeSelector:
        kserve/localmodel: worker
      securityContext:
        runAsNonRoot: true
        seccompProfile:
          type: RuntimeDefault
      serviceAccountName: kserve-localmodelnode-agent
      terminationGracePeriodSeconds: 10
      volumes:
      - hostPath:
          path: /models
          type: DirectoryOrCreate
        name: models
---
apiVersion: cert-manager.io/v1
kind: Certificate
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
  name: kernelcache-root-ca
  namespace: kserve
spec:
  commonName: kernelcache-root-ca
  duration: 8760h
  isCA: true
  issuerRef:
    group: cert-manager.io
    kind: Issuer
    name: selfsigned-issuer
  secretName: kernelcache-root-ca
---
apiVersion: cert-manager.io/v1
kind: Certificate
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
  name: kernelcache-signer
  namespace: kserve
spec:
  commonName: kernelcache-signer
  issuerRef:
    group: cert-manager.io
    kind: Issuer
    name: kernelcache-ca
  secretName: kernelcache-signer
  uris:
  - spiffe://kserve/kernelcache-signer
  usages:
  - digital signature
  - code signing
---
apiVersion: cert-manager.io/v1
kind: Certificate
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
  name: localmodel-serving-cert
  namespace: kserve
spec:
  commonName: localmodel-webhook-server-service.kserve.svc
  dnsNames:
  - localmodel-webhook-server-service.kserve.svc
  issuerRef:
    kind: Issuer
    name: selfsigned-issuer
  secretName: localmodel-webhook-server-cert
---
apiVersion: cert-manager.io/v1
kind: Issuer
metadata:
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
  name: kernelcache-ca
  namespace: kserve
spec:
  ca:
    secretName: kernelcache-root-ca
---
apiVersion: admissionregistration.k8s.io/v1
kind: MutatingWebhookConfiguration
metadata:
  annotations:
    cert-manager.io/inject-ca-from: kserve/localmodel-serving-cert
  creationTimestamp: null
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
  name: kernelcache.serving.kserve.io
webhooks:
- admissionReviewVersions:
  - v1
  clientConfig:
    service:
      name: localmodel-webhook-server-service
      namespace: kserve
      path: /mutate-kernelcache-pods
  failurePolicy: Fail
  matchConditions:
  - expression: has(object.metadata.labels) && 'serving.kserve.io/inferenceservice'
      in object.metadata.labels
    name: inferenceservice-workload
  name: kernelcache.kserve-webhook-server.pod-mutator
  namespaceSelector:
    matchExpressions:
    - key: control-plane
      operator: DoesNotExist
  reinvocationPolicy: IfNeeded
  rules:
  - apiGroups:
    - ""
    apiVersions:
    - v1
    operations:
    - CREATE
    resources:
    - pods
  sideEffects: None
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata:
  annotations:
    cert-manager.io/inject-ca-from: kserve/localmodel-serving-cert
  creationTimestamp: null
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
  name: kernelcachecapture.serving.kserve.io
webhooks:
- admissionReviewVersions:
  - v1
  clientConfig:
    service:
      name: localmodel-webhook-server-service
      namespace: kserve
      path: /validate-kernelcachecapture-status
  failurePolicy: Fail
  name: kernelcachecapture.kserve-webhook-server.status-validator
  rules:
  - apiGroups:
    - serving.kserve.io
    apiVersions:
    - v1alpha1
    operations:
    - UPDATE
    resources:
    - kernelcachecaptures/status
  sideEffects: None
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata:
  annotations:
    cert-manager.io/inject-ca-from: kserve/localmodel-serving-cert
  creationTimestamp: null
  labels:
    app.kubernetes.io/component: localmodel
    app.kubernetes.io/name: kserve
  name: localmodelcache.serving.kserve.io
webhooks:
- admissionReviewVersions:
  - v1beta1
  clientConfig:
    service:
      name: localmodel-webhook-server-service
      namespace: kserve
      path: /validate-serving-kserve-io-v1alpha1-localmodelcache
  failurePolicy: Fail
  name: localmodelcache.kserve-webhook-server.validator
  rules:
  - apiGroups:
    - serving.kserve.io
    apiVersions:
    - v1alpha1
    operations:
    - CREATE
    - UPDATE
    - DELETE
    resources:
    - localmodelcaches
  sideEffects: None
KSERVE_CORE_MANIFEST_EOF
}



main "$@"
