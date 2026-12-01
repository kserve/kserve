import importlib.util
import subprocess
import unittest
from pathlib import Path
from unittest.mock import patch


SCRIPT = Path(__file__).with_name("generate-versions-from-gomod.py")
SPEC = importlib.util.spec_from_file_location("generate_versions", SCRIPT)
generate_versions = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(generate_versions)


class TestEnsureHelmRepo(unittest.TestCase):
    def test_retries_transient_helm_failure(self):
        run = unittest.mock.Mock(
            side_effect=[
                "[]",
                subprocess.CalledProcessError(
                    1, "helm repo add istio https://example.com"
                ),
                "",
            ]
        )

        sleep = unittest.mock.Mock()
        with (
            patch.object(generate_versions, "run", run),
            patch.object(generate_versions.time, "sleep", sleep),
        ):
            generate_versions.ensure_helm_repo("istio", "https://example.com")

        self.assertEqual(run.call_count, 3)
        self.assertEqual(sleep.call_count, 1)
        sleep.assert_called_once_with(2)

    def test_propagates_error_after_exhausted_retries(self):
        run = unittest.mock.Mock(
            side_effect=[
                "[]",
                subprocess.CalledProcessError(
                    1, "helm repo add istio https://example.com"
                ),
                subprocess.CalledProcessError(
                    1, "helm repo add istio https://example.com"
                ),
                subprocess.CalledProcessError(
                    1, "helm repo add istio https://example.com"
                ),
            ]
        )

        sleep = unittest.mock.Mock()
        with (
            patch.object(generate_versions, "run", run),
            patch.object(generate_versions.time, "sleep", sleep),
            self.assertRaises(subprocess.CalledProcessError),
        ):
            generate_versions.ensure_helm_repo("istio", "https://example.com")

        self.assertEqual(run.call_count, 4)
        # Delay between the three attempts, but never after the final failure.
        self.assertEqual(sleep.call_count, 2)
        sleep.assert_has_calls([unittest.mock.call(2), unittest.mock.call(2)])


class TestLlmdVersion(unittest.TestCase):
    def test_prefers_llmd_version_over_the_old_name(self):
        version = generate_versions.resolve_llmd_version(
            {"LLMD_VERSION": "v1.2.3", "LLMD_ROUTER_VERSION": "v0.9.0"}
        )
        self.assertEqual(version, "v1.2.3")

    def test_accepts_the_old_router_name(self):
        version = generate_versions.resolve_llmd_version(
            {"LLMD_ROUTER_VERSION": "v1.0.0"}
        )
        self.assertEqual(version, "v1.0.0")

    def test_rejects_a_missing_pin(self):
        with self.assertRaises(ValueError):
            generate_versions.resolve_llmd_version({})

    def test_managed_section_writes_llmd_version(self):
        section = "".join(
            generate_versions.managed_versions_section(
                {
                    "ISTIO_VERSION": "1.2.3",
                    "KEDA_VERSION": "2.3.4",
                    "OPENTELEMETRY_OPERATOR_VERSION": "0.5.6",
                    "LWS_VERSION": "v1.0.0",
                    "GATEWAY_API_VERSION": "v1.6.2",
                    "GIE_VERSION": "v1.6.2",
                },
                "v1.0.0",
            )
        )
        self.assertIn("LLMD_VERSION=v1.0.0\n", section)
        self.assertNotIn("LLMD_ROUTER_VERSION", section)
        self.assertTrue(section.startswith("# START\n"))
        self.assertTrue(section.endswith("# END\n"))


if __name__ == "__main__":
    unittest.main()
