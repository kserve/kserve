import importlib.util
import tempfile
import unittest
from pathlib import Path


SCRIPT = Path(__file__).with_name("sync-llmd-versions.py")
SPEC = importlib.util.spec_from_file_location("sync_llmd_versions", SCRIPT)
sync_llmd = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(sync_llmd)


SCHEDULER = """\
apiVersion: serving.kserve.io/v1alpha2
kind: LLMInferenceServiceConfig
metadata:
  name: kserve-config-llm-scheduler
spec:
  router:
    scheduler:
      annotations:
        "app.kubernetes.io/version": "0.11.0"
      template:
        containers:
          - name: main
            image: ghcr.io/llm-d/llm-d-router-endpoint-picker:v0.11.0
"""

TEMPLATE = """\
containers:
  - name: main
    image: ghcr.io/llm-d/llm-d-cuda:v0.9.0
  - name: llm-d-routing-sidecar
    image: ghcr.io/llm-d/llm-d-router-disagg-sidecar:v0.11.0
  - name: evictor
    image: ghcr.io/llm-d-incubation/kv-cache-evictor@sha256:abc
"""

SAMPLE = """\
containers:
  - name: main
    image: ghcr.io/llm-d/llm-d-inference-sim:v0.10.0
  - name: rocm
    image: ghcr.io/llm-d/llm-d-rocm:v0.9.0
  - name: dev
    image: ghcr.io/llm-d/llm-d-inference-sim-dev:1d5ad96
  - name: digested
    image: ghcr.io/llm-d/llm-d-inference-sim:v0.10.0@sha256:abc
  - name: digested-multidigit
    image: ghcr.io/llm-d/llm-d-inference-sim:v0.10.12@sha256:abc
  - name: prerelease
    image: ghcr.io/llm-d/llm-d-inference-sim:v1.0.0-rc.1
  - name: multidigit
    image: ghcr.io/llm-d/llm-d-inference-sim:v0.10.12
"""

FROZEN = """\
image: ghcr.io/llm-d/llm-d-router-endpoint-picker:v0.4.0
"""


class TestSyncLlmdVersions(unittest.TestCase):
    def _tree(self, root):
        (root / "config/llmisvcconfig").mkdir(parents=True)
        (root / "docs/samples/llmisvc").mkdir(parents=True)
        (root / "install/v0.16.0").mkdir(parents=True)
        (root / "config/llmisvcconfig/config-llm-scheduler.yaml").write_text(SCHEDULER)
        (root / "config/llmisvcconfig/config-llm-template.yaml").write_text(TEMPLATE)
        (root / "docs/samples/llmisvc/sim.yaml").write_text(SAMPLE)
        (root / "install/v0.16.0/kserve-cluster-resources.yaml").write_text(FROZEN)

    def test_stamps_aligned_images_and_leaves_the_rest(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._tree(root)
            changed = sync_llmd.sync(root, "v1.2.3")

            scheduler = (
                root / "config/llmisvcconfig/config-llm-scheduler.yaml"
            ).read_text()
            template = (
                root / "config/llmisvcconfig/config-llm-template.yaml"
            ).read_text()
            sample = (root / "docs/samples/llmisvc/sim.yaml").read_text()
            frozen = (
                root / "install/v0.16.0/kserve-cluster-resources.yaml"
            ).read_text()

            self.assertIn(
                "ghcr.io/llm-d/llm-d-router-endpoint-picker:v1.2.3", scheduler
            )
            self.assertIn('"app.kubernetes.io/version": "1.2.3"', scheduler)
            self.assertNotIn("0.11.0", scheduler)

            self.assertIn("ghcr.io/llm-d/llm-d-cuda:v0.9.0", template)
            self.assertIn("ghcr.io/llm-d/llm-d-router-disagg-sidecar:v1.2.3", template)
            self.assertIn(
                "ghcr.io/llm-d-incubation/kv-cache-evictor@sha256:abc", template
            )

            self.assertIn("ghcr.io/llm-d/llm-d-inference-sim:v1.2.3\n", sample)
            self.assertIn("ghcr.io/llm-d/llm-d-rocm:v0.9.0", sample)
            self.assertIn("ghcr.io/llm-d/llm-d-inference-sim-dev:1d5ad96", sample)
            self.assertIn(
                "ghcr.io/llm-d/llm-d-inference-sim:v0.10.0@sha256:abc", sample
            )
            self.assertIn(
                "ghcr.io/llm-d/llm-d-inference-sim:v0.10.12@sha256:abc", sample
            )
            self.assertIn("ghcr.io/llm-d/llm-d-inference-sim:v1.0.0-rc.1", sample)
            self.assertNotIn("llm-d-inference-sim:v0.10.12\n", sample)

            self.assertEqual(frozen, FROZEN)
            self.assertEqual(
                {path.relative_to(root).as_posix() for path in changed},
                {
                    "config/llmisvcconfig/config-llm-scheduler.yaml",
                    "config/llmisvcconfig/config-llm-template.yaml",
                    "docs/samples/llmisvc/sim.yaml",
                },
            )

            self.assertEqual(sync_llmd.sync(root, "v1.2.3"), [])

    def test_rejects_a_non_release_pin(self):
        with self.assertRaises(ValueError):
            sync_llmd.sync(Path("."), "v1.0.0-rc.1")

    def test_scheduler_annotation_must_be_singular(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._tree(root)
            path = root / "config/llmisvcconfig/config-llm-scheduler.yaml"
            path.write_text(path.read_text() + SCHEDULER)
            with self.assertRaises(ValueError):
                sync_llmd.sync(root, "v1.0.0")


if __name__ == "__main__":
    unittest.main()
