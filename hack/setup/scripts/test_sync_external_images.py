import importlib.util
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).with_name("sync-external-images.py")
SPEC = importlib.util.spec_from_file_location("sync_external_images", SCRIPT)
sync = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(sync)


KUSTOMIZE = """images:
- name: tensorflow-serving
  newName: tensorflow/serving
  newTag: 0.0.0

- name: mlserver
  newName: docker.io/seldonio/mlserver
  newTag: 1.5.0

- name: kserve-tritonserver
  newName: nvcr.io/nvidia/tritonserver
  newTag: old

- name: kserve-torchserve
  newName: pytorch/torchserve-kfs
  newTag: old

- name: vllmserver
  newName: vllm/vllm-openai
  newTag: stale
"""

VALUES = """kserve:
  servingruntime:
    tensorflow:
      disabled: false
      image: tensorflow/serving
      tag: 0.0.0
      imagePullPolicy: IfNotPresent
    mlserver:
      disabled: false
      image: docker.io/seldonio/mlserver
      tag: 1.5.0
      modelClassPlaceholder: "{{.Labels.modelClass}}"
    tritonserver:
      disabled: false
      image: nvcr.io/nvidia/tritonserver
      tag: old
    torchserve:
      disabled: false
      image: pytorch/torchserve-kfs
      tag: old
    vllmserver:
      disabled: false
      image: vllm/vllm-openai
      tag: stale
"""

IMAGES = {
    "VLLM": ("vllm/vllm-openai", "latest"),
    "MLSERVER": ("docker.io/seldonio/mlserver", "1.7.1"),
    "TENSORFLOW_SERVING": ("tensorflow/serving", "2.6.2"),
    "TRITONSERVER": ("nvcr.io/nvidia/tritonserver", "23.05-py3"),
    "TORCHSERVE": ("pytorch/torchserve-kfs", "0.9.0"),
}


class TestSyncExternalImages(unittest.TestCase):
    def test_kustomization_rewrites_only_external_runtime_tags(self):
        out = sync.sync_kustomization(KUSTOMIZE, IMAGES)
        self.assertIn("newTag: 1.7.1", out)
        self.assertIn("newTag: 2.6.2", out)
        self.assertIn("newTag: 23.05-py3", out)
        self.assertIn("newTag: 0.9.0", out)
        self.assertIn("newTag: latest", out)
        self.assertNotIn("newTag: 1.5.0", out)
        self.assertNotIn("newTag: stale", out)

    def test_chart_values_aligns_mlserver_with_canonical_tag(self):
        out = sync.sync_chart_values(VALUES, IMAGES)
        self.assertIn(
            "      image: docker.io/seldonio/mlserver\n      tag: 1.7.1\n", out
        )
        self.assertIn("      tag: 2.6.2\n", out)
        self.assertNotIn("tag: 1.5.0", out)

    def test_parse_deps_reads_manual_section(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "kserve-deps.env"
            path.write_text(
                "MLSERVER_IMAGE=docker.io/seldonio/mlserver\n"
                "MLSERVER_TAG=1.7.1\n"
                "# comment\n"
                "VLLM_IMAGE=vllm/vllm-openai\n"
                "VLLM_TAG=latest\n"
            )
            deps = sync.parse_deps(path)
        self.assertEqual(deps["MLSERVER_TAG"], "1.7.1")
        self.assertEqual(deps["VLLM_IMAGE"], "vllm/vllm-openai")

    def test_missing_entry_is_an_error(self):
        with self.assertRaises(SystemExit) as ctx:
            sync.sync_kustomization("images:\n- name: other\n  newTag: 1\n", IMAGES)
        self.assertIn("vllmserver", str(ctx.exception))


if __name__ == "__main__":
    unittest.main()
