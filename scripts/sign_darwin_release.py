#!/usr/bin/env python3
"""Sign and verify the native release. Signing identities stay in the local Keychain."""
import argparse
import hashlib
from pathlib import Path
import re
import ssl
import subprocess

DEVELOPER_ID_PREFIX = "Developer ID Application:"
DEVELOPER_ID_REQUIREMENT = (
    "anchor apple generic"
    " and certificate 1[field.1.2.840.113635.100.6.2.6] exists"
    " and certificate leaf[field.1.2.840.113635.100.6.1.13] exists"
)


def run(*argv, input_text=None, timeout=30):
    result = subprocess.run(argv, input=input_text, capture_output=True, text=True, timeout=timeout)
    if result.returncode:
        raise ValueError(f"{Path(argv[0]).name} failed (exit {result.returncode}): {result.stderr.strip()}")
    return result.stdout + result.stderr


def valid_identities(output):
    return {
        fingerprint: name
        for fingerprint, name in re.findall(r'^\s*\d+\) ([A-F0-9]{40}) "([^"\n]+)"\s*$', output, re.MULTILINE)
        if name.startswith(DEVELOPER_ID_PREFIX)
    }


def certificate_expirations(pem_bundle, fingerprints):
    dates = {}
    for pem in re.findall(r"-----BEGIN CERTIFICATE-----.*?-----END CERTIFICATE-----", pem_bundle, re.DOTALL):
        fingerprint = hashlib.sha1(ssl.PEM_cert_to_DER_cert(pem)).hexdigest().upper()
        if fingerprint in fingerprints:
            end_date = run("/usr/bin/openssl", "x509", "-noout", "-enddate", input_text=pem + "\n").strip()
            dates[fingerprint] = ssl.cert_time_to_seconds(end_date.removeprefix("notAfter="))
    return dates


def choose_identity(selector, identities, expirations):
    if selector == "auto":
        if not identities:
            raise ValueError("no valid Developer ID Application identity found; use CODESIGN_IDENTITY=- only for local testing")
        if identities.keys() - expirations.keys():
            raise ValueError("could not read every valid Developer ID certificate's expiration; select a SHA-1 explicitly")
        return max(identities, key=lambda fingerprint: (expirations[fingerprint], fingerprint))

    matches = [fingerprint for fingerprint, name in identities.items()
               if selector.upper() == fingerprint or selector == name]
    if len(matches) != 1:
        raise ValueError("CODESIGN_IDENTITY must identify exactly one valid Developer ID Application identity; use its SHA-1 if the name is ambiguous")
    return matches[0]


def sign_and_verify(binary, identifier, selector):
    identity = "-"
    if selector != "-":
        identities = valid_identities(run("/usr/bin/security", "find-identity", "-v", "-p", "codesigning"))
        expirations = {}
        if selector == "auto" and identities:
            certificates = run("/usr/bin/security", "find-certificate", "-a", "-c", DEVELOPER_ID_PREFIX, "-p")
            expirations = certificate_expirations(certificates, identities)
        identity = choose_identity(selector, identities, expirations)

    flags = ["--timestamp=none"] if identity == "-" else ["--options", "runtime", "--timestamp"]
    run("/usr/bin/codesign", "--force", "--sign", identity, "--identifier", identifier,
        *flags, str(binary), timeout=120)
    verification = [] if identity == "-" else ["-R=" + DEVELOPER_ID_REQUIREMENT]
    run("/usr/bin/codesign", "--verify", "--strict", "--verbose=2", *verification, str(binary))
    metadata = run("/usr/bin/codesign", "--display", "--verbose=2", str(binary))
    verify_metadata(metadata, identifier, developer_id=identity != "-")


def verify_metadata(metadata, identifier, *, developer_id):
    fields = dict(line.split("=", 1) for line in metadata.splitlines() if "=" in line)
    if fields.get("Identifier") != identifier:
        raise ValueError("signature code identifier does not match CODESIGN_IDENTIFIER")
    if developer_id:
        if not re.fullmatch(r"[A-Z0-9]{10}", fields.get("TeamIdentifier", "")):
            raise ValueError("Developer ID signature is missing a valid TeamIdentifier")
        if not fields.get("Timestamp") or not re.search(r"flags=0x[0-9a-f]+\([^)]*\bruntime\b", metadata):
            raise ValueError("Developer ID signature requires the hardened runtime and a secure timestamp")
    elif fields.get("Signature") != "adhoc":
        raise ValueError("expected an ad-hoc signature")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--identifier", required=True)
    parser.add_argument("--identity", required=True)
    parser.add_argument("binary", type=Path)
    args = parser.parse_args()
    if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9.-]*", args.identifier):
        parser.error("invalid code identifier")
    try:
        sign_and_verify(args.binary.resolve(), args.identifier, args.identity)
    except subprocess.TimeoutExpired as exc:
        parser.exit(2, f"Darwin release signing: {Path(exc.cmd[0]).name} timed out\n")
    except (OSError, ValueError) as exc:
        parser.exit(2, f"Darwin release signing: {exc}\n")


if __name__ == "__main__":
    main()
