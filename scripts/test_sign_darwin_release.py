"""Exercise release signing policy without a macOS Keychain."""
from pathlib import Path
import subprocess
from unittest import TestCase, mock

import sign_darwin_release as signing


class SigningTests(TestCase):
    older = "A" * 40
    newer = "B" * 40
    unrelated = "C" * 40
    name = "Developer ID Application: Example"
    identifier = "dev.hostctl.hostctl"
    metadata = (
        "Identifier=dev.hostctl.hostctl\nTeamIdentifier=EXAMPLE123\n"
        "CodeDirectory flags=0x10000(runtime)\nTimestamp=Jan 1, 2026 at 00:00\n"
    )

    def test_parse_and_select_identities(self):
        output = (f'  1) {self.older} "{self.name}"\n'
                  f'  2) {self.newer} "{self.name}"\n'
                  f'  3) {self.unrelated} "Apple Development: Example"\n'
                  '     3 valid identities found\n')
        identities = signing.valid_identities(output)
        self.assertEqual(identities, {self.older: self.name, self.newer: self.name})
        self.assertEqual(signing.choose_identity("auto", identities, {self.older: 10, self.newer: 20}), self.newer)
        self.assertEqual(signing.choose_identity("auto", identities, {self.older: 20, self.newer: 10}), self.older)
        self.assertEqual(signing.choose_identity("auto", identities, {self.older: 20, self.newer: 20}), self.newer)
        self.assertEqual(signing.choose_identity(self.older.lower(), identities, {}), self.older)
        self.assertEqual(signing.choose_identity(self.name, {self.older: self.name}, {}), self.older)
        with self.assertRaisesRegex(ValueError, "exactly one"):
            signing.choose_identity(self.name, identities, {})
        with self.assertRaisesRegex(ValueError, "expiration"):
            signing.choose_identity("auto", identities, {self.newer: 20})
        with self.assertRaisesRegex(ValueError, "no valid"):
            signing.choose_identity("auto", {}, {})

    def test_developer_id_signs_and_verifies(self):
        binary = Path("/tmp/hostctl-release")
        identities = f'1) {self.newer} "{self.name}"\n'
        with mock.patch.object(signing, "run", side_effect=[identities, "", "", self.metadata]) as run:
            signing.sign_and_verify(binary, self.identifier, self.newer)
        self.assertEqual(run.call_args_list, [
            mock.call("/usr/bin/security", "find-identity", "-v", "-p", "codesigning"),
            mock.call("/usr/bin/codesign", "--force", "--sign", self.newer, "--identifier", self.identifier,
                      "--options", "runtime", "--timestamp", str(binary), timeout=120),
            mock.call("/usr/bin/codesign", "--verify", "--strict", "--verbose=2",
                      "-R=" + signing.DEVELOPER_ID_REQUIREMENT, str(binary)),
            mock.call("/usr/bin/codesign", "--display", "--verbose=2", str(binary)),
        ])

    def test_ad_hoc_is_explicit(self):
        binary = Path("/tmp/hostctl-release")
        with mock.patch.object(signing, "run", side_effect=["", "", f"Identifier={self.identifier}\nSignature=adhoc\n"]) as run:
            signing.sign_and_verify(binary, self.identifier, "-")
        self.assertEqual(run.call_args_list[0],
                         mock.call("/usr/bin/codesign", "--force", "--sign", "-", "--identifier", self.identifier,
                                   "--timestamp=none", str(binary), timeout=120))
        with mock.patch.object(signing, "run", return_value="0 valid identities found") as run:
            with self.assertRaisesRegex(ValueError, "no valid"):
                signing.sign_and_verify(binary, self.identifier, "auto")
        run.assert_called_once()

    def test_release_metadata_is_required(self):
        for old, new, error in [
            (self.identifier, "different", "identifier"),
            ("EXAMPLE123", "not set", "TeamIdentifier"),
            ("Timestamp=", "Other=", "secure timestamp"),
            ("(runtime)", "(adhoc)", "hardened runtime"),
        ]:
            with self.subTest(error=error), self.assertRaisesRegex(ValueError, error):
                signing.verify_metadata(self.metadata.replace(old, new), self.identifier, developer_id=True)

    def test_failed_signing_stops_before_verification(self):
        identities = f'1) {self.newer} "{self.name}"\n'
        with mock.patch.object(signing.subprocess, "run", side_effect=[
            subprocess.CompletedProcess([], 0, identities, ""),
            subprocess.CompletedProcess([], 1, "", "timestamp service is unavailable"),
        ]) as run:
            with self.assertRaisesRegex(ValueError, "timestamp service is unavailable"):
                signing.sign_and_verify(Path("/tmp/hostctl-release"), self.identifier, self.newer)
        self.assertEqual(run.call_count, 2)
