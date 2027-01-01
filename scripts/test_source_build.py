"""Release inventory checks without Xcode or a production binary."""

import importlib.util
from pathlib import Path
import unittest

spec = importlib.util.spec_from_file_location("verify", Path(__file__).with_name("verify-source-build.py"))
verify = importlib.util.module_from_spec(spec)
spec.loader.exec_module(verify)


class HelperModules(unittest.TestCase):
    def setUp(self):
        self.dep = {"Path": "example.org/tool", "Version": "v1.0.0", "Sum": "h1:fixture"}
        flags = {"GOOS": "darwin", "GOARCH": "arm64", "CGO_ENABLED": "1", "-trimpath": "true"}
        self.info = {"Path": "github.com/stokaro/taskline/cmd/taskline", "Deps": [self.dep],
                     "Settings": [{"Key": key, "Value": value} for key, value in flags.items()]}

    def test_inventory(self):
        self.assertEqual(verify.helper_modules(self.info),
                         {"example.org/tool": {"version": "v1.0.0", "sum": "h1:fixture"}})

    def test_wrong_build(self):
        with self.assertRaisesRegex(RuntimeError, "wrong helper"):
            verify.helper_modules(dict(self.info, Path="example.org/other"))
        for flag in self.info["Settings"]:
            with self.subTest(key=flag["Key"]), self.assertRaisesRegex(RuntimeError, "setting"):
                other = [item for item in self.info["Settings"] if item != flag]
                verify.helper_modules(dict(self.info, Settings=other))

    def test_unreproducible_dependencies(self):
        for deps in ([], [self.dep, self.dep], [dict(self.dep, Sum="")], [dict(self.dep, Version="")],
                     [dict(self.dep, Replace={"Path": "../local"})]):
            with self.subTest(deps=deps), self.assertRaises(RuntimeError):
                verify.helper_modules(dict(self.info, Deps=deps))


if __name__ == "__main__":
    unittest.main()
