#!/usr/bin/env python3
"""Prepare a minimal portable Poppler (pdftoppm) runtime tree for release packaging.

Supports:
  - windows-amd64: downloads & trims the official oschwartz10612/poppler-windows release ZIP
                   (keeping only pdftoppm.exe, its DLLs, and share/poppler CJK data).
  - linux-amd64 / linux-arm64: collects the host's pdftoppm binary, non-glibc shared libraries,
                   and /usr/share/poppler data into a self-contained portable directory.

Usage:
  python3 scripts/fetch_poppler.py --target windows-amd64 --out .poppler
  python3 scripts/fetch_poppler.py --target linux-amd64 --out .poppler
"""

import argparse
import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess
import tempfile
import urllib.request
from zipfile import ZipFile

USER_AGENT = "file-preview-release-builder/1.0"
POPPLER_WIN_API = "https://api.github.com/repos/oschwartz10612/poppler-windows/releases/latest"

# Core glibc/kernel libraries that must come from the target host rather than being bundled.
LINUX_SYSTEM_LIB_PREFIXES = (
    "linux-vdso.so",
    "ld-linux",
    "libc.so",
    "libm.so",
    "libdl.so",
    "librt.so",
    "libpthread.so",
    "libresolv.so",
    "libnss_",
    "libgcc_s.so",
    "libstdc++.so",
)


def http_get_json(url):
    headers = {"User-Agent": USER_AGENT, "Accept": "application/vnd.github+json"}
    token = os.environ.get("GITHUB_TOKEN", "").strip()
    if token:
        headers["Authorization"] = f"Bearer {token}"
    req = urllib.request.Request(url, headers=headers)
    with urllib.request.urlopen(req, timeout=30) as resp:
        return json.loads(resp.read().decode("utf-8"))


def download_file(url, dest):
    print(f"Downloading {url} -> {dest}", flush=True)
    req = urllib.request.Request(url, headers={"User-Agent": USER_AGENT})
    with urllib.request.urlopen(req, timeout=300) as resp, dest.open("wb") as out:
        shutil.copyfileobj(resp, out, length=1024 * 1024)
    size_mb = dest.stat().st_size / (1024 * 1024)
    print(f"Downloaded {size_mb:.1f} MiB", flush=True)


def resolve_windows_poppler_url():
    override = os.environ.get("POPPLER_WIN_URL", "").strip()
    if override:
        return override
    release = http_get_json(POPPLER_WIN_API)
    for asset in release.get("assets", []):
        name = asset.get("name", "")
        if re.fullmatch(r"Release-[0-9._-]+\.zip", name):
            return asset["browser_download_url"]
    raise SystemExit(f"Could not find Release-*.zip asset in {POPPLER_WIN_API}")


def prepare_windows(out_root):
    target_dir = out_root / "windows-amd64"
    if target_dir.exists():
        shutil.rmtree(target_dir)
    url = resolve_windows_poppler_url()

    with tempfile.TemporaryDirectory(prefix="poppler-win-") as tmp:
        tmp_path = Path(tmp).resolve()
        zip_path = tmp_path / "poppler.zip"
        extract_dir = tmp_path / "extracted"
        extract_dir.mkdir()

        download_file(url, zip_path)
        with ZipFile(zip_path) as zf:
            zf.extractall(extract_dir)

        pdftoppm_hits = sorted(extract_dir.rglob("pdftoppm.exe"))
        if not pdftoppm_hits:
            raise SystemExit(f"pdftoppm.exe not found inside {url}")
        pdftoppm = pdftoppm_hits[0]
        src_bin = pdftoppm.parent
        # Locate share/poppler (usually sibling of bin/ under Library/share/poppler or share/poppler).
        share_poppler = None
        for ancestor in (src_bin.parent, src_bin.parent.parent):
            cand = ancestor / "share" / "poppler"
            if cand.is_dir():
                share_poppler = cand
                break

        dst_bin = target_dir / "bin"
        dst_bin.mkdir(parents=True, exist_ok=True)
        shutil.copy2(pdftoppm, dst_bin / "pdftoppm.exe")
        dll_count = 0
        for dll in sorted(src_bin.glob("*.dll")):
            shutil.copy2(dll, dst_bin / dll.name)
            dll_count += 1
        print(f"Copied pdftoppm.exe + {dll_count} DLLs -> {dst_bin}", flush=True)

        if share_poppler is not None:
            shutil.copytree(share_poppler, target_dir / "share" / "poppler")
            print(f"Copied Poppler CJK/encoding data -> {target_dir / 'share' / 'poppler'}", flush=True)

        for notice in sorted(extract_dir.rglob("*")):
            if notice.is_file() and notice.name.upper() in ("COPYING", "LICENSE", "LICENSE.TXT"):
                shutil.copy2(notice, target_dir / "LICENSE.txt")
                break

        if platform.system().lower() == "windows":
            res = subprocess.run([str(dst_bin / "pdftoppm.exe"), "-v"], capture_output=True, text=True, check=True)
            print(f"Verified: {(res.stderr or res.stdout).strip().splitlines()[0]}", flush=True)

    print(f"Ready: {target_dir}", flush=True)


def parse_version_tuple(raw):
    return tuple(int(part) for part in raw.split("."))


def max_glibc_version(elf_path):
    tool = shutil.which("readelf")
    if tool:
        out = subprocess.check_output([tool, "-V", str(elf_path)], text=True, errors="replace")
    else:
        objdump = shutil.which("objdump")
        if not objdump:
            raise SystemExit("Neither readelf nor objdump is available to check --max-glibc.")
        out = subprocess.check_output([objdump, "-T", str(elf_path)], text=True, errors="replace")
    versions = [parse_version_tuple(m) for m in re.findall(r"GLIBC_([0-9]+(?:\.[0-9]+)+)", out)]
    return max(versions) if versions else (0, 0)


def verify_max_glibc(target_dir, max_glibc_str):
    limit = parse_version_tuple(max_glibc_str)
    offenders = []
    candidates = [target_dir / "bin" / "pdftoppm"]
    lib_dir = target_dir / "lib"
    if lib_dir.is_dir():
        candidates.extend(sorted(p for p in lib_dir.iterdir() if p.is_file()))
    highest = (0, 0)
    for elf in candidates:
        ver = max_glibc_version(elf)
        if ver > highest:
            highest = ver
        if ver > limit:
            offenders.append((elf.name, ".".join(str(x) for x in ver)))
    if offenders:
        detail = ", ".join(f"{name} (GLIBC_{ver})" for name, ver in offenders[:10])
        raise SystemExit(
            f"Bundled Poppler exceeds --max-glibc {max_glibc_str}: {detail}\n"
            f"Collect Linux Poppler inside a low-glibc container (e.g. debian:bullseye-slim, glibc 2.31)."
        )
    print(f"Verified max GLIBC requirement: {'.'.join(str(x) for x in highest)} <= {max_glibc_str}", flush=True)


def host_linux_arch():
    machine = platform.machine().lower()
    return {
        "x86_64": "amd64",
        "amd64": "amd64",
        "aarch64": "arm64",
        "arm64": "arm64",
    }.get(machine, machine)


def is_linux_system_lib(name):
    return any(name.startswith(prefix) for prefix in LINUX_SYSTEM_LIB_PREFIXES)


def prepare_linux(out_root, arch, max_glibc=None):
    if platform.system().lower() != "linux":
        raise SystemExit(f"linux-{arch} portable poppler must be collected on a Linux {arch} host.")
    if host_linux_arch() != arch:
        raise SystemExit(f"Host arch is {host_linux_arch()}, cannot collect linux-{arch} binaries.")

    pdftoppm_path = shutil.which("pdftoppm")
    if not pdftoppm_path:
        raise SystemExit("pdftoppm not found on PATH. Install poppler-utils and poppler-data first.")

    target_dir = out_root / f"linux-{arch}"
    if target_dir.exists():
        shutil.rmtree(target_dir)
    dst_bin = target_dir / "bin"
    dst_lib = target_dir / "lib"
    dst_bin.mkdir(parents=True, exist_ok=True)
    dst_lib.mkdir(parents=True, exist_ok=True)

    shutil.copy2(pdftoppm_path, dst_bin / "pdftoppm")
    os.chmod(dst_bin / "pdftoppm", 0o755)

    ldd_out = subprocess.check_output(["ldd", pdftoppm_path], text=True)
    copied_libs = []
    for line in ldd_out.splitlines():
        match = re.search(r"=>\s+(\S+)\s+\(0x", line)
        if not match:
            continue
        lib_path = Path(match.group(1))
        if not lib_path.is_file():
            continue
        soname = line.strip().split()[0]
        if is_linux_system_lib(soname):
            continue
        resolved = lib_path.resolve()
        shutil.copy2(resolved, dst_lib / soname)
        copied_libs.append(soname)
    print(f"Copied pdftoppm + {len(copied_libs)} shared libraries -> {target_dir}", flush=True)

    share_src = Path("/usr/share/poppler")
    if share_src.is_dir():
        shutil.copytree(share_src, target_dir / "share" / "poppler")
        print(f"Copied /usr/share/poppler -> {target_dir / 'share' / 'poppler'}", flush=True)

    for doc in (Path("/usr/share/doc/poppler-utils/copyright"), Path("/usr/share/doc/libpoppler-dev/copyright")):
        if doc.is_file():
            shutil.copy2(doc, target_dir / "LICENSE.txt")
            break

    if max_glibc:
        verify_max_glibc(target_dir, max_glibc)

    env = {
        **os.environ,
        "LD_LIBRARY_PATH": str(dst_lib),
        "POPPLER_DATADIR": str(target_dir / "share" / "poppler"),
    }
    res = subprocess.run([str(dst_bin / "pdftoppm"), "-v"], env=env, capture_output=True, text=True, check=True)
    print(f"Verified: {(res.stderr or res.stdout).strip().splitlines()[0]}", flush=True)
    print(f"Ready: {target_dir}", flush=True)


def main():
    parser = argparse.ArgumentParser(description="Prepare portable Poppler (pdftoppm) runtime for packaging.")
    parser.add_argument("--target", choices=("windows-amd64", "linux-amd64", "linux-arm64"), required=True)
    parser.add_argument("--out", type=Path, required=True, help="poppler-root output dir (creates <out>/<target>)")
    parser.add_argument("--max-glibc", default="", help="fail if collected Linux ELF binaries require GLIBC newer than this version (e.g. 2.31)")
    args = parser.parse_args()

    out_root = args.out.resolve()
    out_root.mkdir(parents=True, exist_ok=True)
    if args.target == "windows-amd64":
        prepare_windows(out_root)
    else:
        _, arch = args.target.split("-", 1)
        prepare_linux(out_root, arch, max_glibc=args.max_glibc.strip() or None)


if __name__ == "__main__":
    main()
