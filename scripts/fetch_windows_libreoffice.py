#!/usr/bin/env python3
"""Download and extract official LibreOffice x86-64 for Windows into a portable runtime tree.

Intended for CI (`windows-latest`) before calling:
  python scripts/package_release.py --target windows-amd64 --libreoffice-root <out>
"""

import argparse
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import urllib.request

STABLE_INDEX = "https://download.documentfoundation.org/libreoffice/stable/"
USER_AGENT = "file-preview-release-builder/1.0"
REQUIRED_REGISTRY = ("writer.xcd", "calc.xcd", "impress.xcd")
RUNTIME_DLL_PATTERNS = ("vcruntime*.dll", "msvcp*.dll", "concrt*.dll")


def fetch_text(url):
    req = urllib.request.Request(url, headers={"User-Agent": USER_AGENT})
    with urllib.request.urlopen(req, timeout=30) as resp:
        return resp.read().decode("utf-8", errors="replace")


def parse_version_tuple(ver):
    return tuple(int(part) for part in ver.split("."))


def resolve_latest_msi_url():
    override = os.environ.get("LIBREOFFICE_WIN_URL", "").strip()
    if override:
        return override

    index_html = fetch_text(STABLE_INDEX)
    versions = sorted(
        set(re.findall(r'href="(\d+\.\d+\.\d+)/"', index_html)),
        key=parse_version_tuple,
        reverse=True,
    )
    if not versions:
        raise SystemExit(f"Could not find any LibreOffice stable versions at {STABLE_INDEX}")

    for ver in versions:
        dir_url = f"{STABLE_INDEX}{ver}/win/x86_64/"
        try:
            listing = fetch_text(dir_url)
        except OSError:
            continue
        matches = re.findall(r'href="(LibreOffice_[0-9.]+_Win_x86-64\.msi)"', listing)
        if matches:
            return dir_url + matches[0]
    raise SystemExit(f"Could not locate Windows x86-64 MSI under {STABLE_INDEX} (checked {versions})")


def download_file(url, dest):
    print(f"Downloading {url} -> {dest}", flush=True)
    req = urllib.request.Request(url, headers={"User-Agent": USER_AGENT})
    with urllib.request.urlopen(req, timeout=300) as resp, dest.open("wb") as out:
        shutil.copyfileobj(resp, out, length=1024 * 1024)
    size_mb = dest.stat().st_size / (1024 * 1024)
    print(f"Downloaded {size_mb:.1f} MiB", flush=True)
    if dest.stat().st_size < 50 * 1024 * 1024:
        raise SystemExit(f"Downloaded MSI looks unexpectedly small: {dest.stat().st_size} bytes")


def find_office_root(extract_dir):
    for soffice in sorted(extract_dir.rglob("soffice.com")):
        if soffice.parent.name.lower() != "program":
            continue
        office = soffice.parent.parent
        reg_dir = office / "share" / "registry"
        if all((reg_dir / name).is_file() for name in REQUIRED_REGISTRY):
            return office
    raise SystemExit(f"Could not locate extracted program/soffice.com + share/registry under {extract_dir}")


def bundle_vcpp_runtime(extract_dir, program_dir):
    copied = []
    for search_name in ("System64", "System32", "Windows"):
        root = extract_dir / search_name
        if not root.is_dir():
            continue
        for pattern in RUNTIME_DLL_PATTERNS:
            for dll in root.rglob(pattern):
                if not dll.is_file():
                    continue
                target = program_dir / dll.name
                if not target.exists():
                    shutil.copy2(dll, target)
                    copied.append(dll.name)
    if copied:
        print(f"Bundled VC++ runtime DLLs into program/: {', '.join(sorted(set(copied)))}", flush=True)


def main():
    parser = argparse.ArgumentParser(description="Fetch & extract portable LibreOffice x86-64 for Windows.")
    parser.add_argument("--out", type=Path, required=True, help="libreoffice-root output dir (creates <out>/windows-amd64)")
    args = parser.parse_args()

    url = resolve_latest_msi_url()
    out_root = args.out.resolve()
    target_dir = out_root / "windows-amd64"
    if target_dir.exists():
        shutil.rmtree(target_dir)
    out_root.mkdir(parents=True, exist_ok=True)

    with tempfile.TemporaryDirectory(prefix="lo-win-fetch-") as tmp:
        tmp_path = Path(tmp).resolve()
        msi_path = tmp_path / "libreoffice.msi"
        extract_dir = tmp_path / "extracted"
        extract_dir.mkdir()

        download_file(url, msi_path)
        print(f"Extracting MSI via msiexec /a into {extract_dir} ...", flush=True)
        subprocess.run(
            ["msiexec", "/a", str(msi_path), "/qn", f"TARGETDIR={extract_dir}"],
            check=True,
        )

        office = find_office_root(extract_dir)
        print(f"Located LibreOffice runtime root: {office}", flush=True)
        bundle_vcpp_runtime(extract_dir, office / "program")

        for bloat in ("help", "readmes"):
            bloat_dir = office / bloat
            if bloat_dir.is_dir():
                shutil.rmtree(bloat_dir, ignore_errors=True)

        soffice = office / "program" / "soffice.com"
        print(f"Smoke-testing {soffice} --version ...", flush=True)
        res = subprocess.run([str(soffice), "--version"], capture_output=True, text=True, check=True)
        print(f"Verified: {(res.stdout or res.stderr).strip()}", flush=True)

        shutil.move(str(office), str(target_dir))
    print(f"Ready: {target_dir}", flush=True)


if __name__ == "__main__":
    main()
