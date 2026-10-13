import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

import check_maintenance_identity as identity


class IdentityTests(unittest.TestCase):
    def test_byte_match_drift_and_missing_sibling_are_distinct(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            source, installed = root/'source', root/'installed'
            source.mkdir()
            installed.mkdir()
            for a, b in identity.FILES.items():
                (source/a).write_text('reviewed reader\n')
                (installed/b).write_text('reviewed reader\n')
            paths = list(root.rglob('*'))
            self.assertTrue(identity.compare(source, installed)['ok'])
            self.assertEqual(paths, list(root.rglob('*')))
            (installed/'maintenance_sources.py').write_text('edited\n')
            result = identity.compare(source, installed)
            self.assertFalse(result['ok'])
            self.assertEqual(result['files'][1]['state'], 'drifted')
            (installed/'maintenance_sources.py').unlink()
            self.assertEqual(identity.compare(source, installed)['files'][1]['state'], 'unavailable')

    def test_cli_never_claims_a_missing_installation_matches(self):
        with tempfile.TemporaryDirectory() as tmp:
            proc = subprocess.run([sys.executable, str(Path(identity.__file__)), '--installed-dir', tmp],
                                  capture_output=True, text=True, check=False)
            self.assertEqual(proc.returncode, 1)
            result = json.loads(proc.stdout)
            self.assertFalse(result['ok'])
            self.assertEqual(list(Path(tmp).iterdir()), [])
            self.assertIn('reader_files_modified', result['expected_source'])


if __name__ == '__main__':
    unittest.main()
