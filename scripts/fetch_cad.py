#!/usr/bin/env python3
"""Prepare a minimal portable LibreDWG (dwg2dxf) runtime tree for release packaging.

Supports:
  - windows-amd64: downloads & trims the official GNU LibreDWG win64 release ZIP
                   (keeping only dwg2dxf.exe, its runtime DLLs, and license notices).
  - linux-amd64 / linux-arm64: builds dwg2dxf from the official LibreDWG release
                   tarball (statically linking libredwg, supporting native build or
                   aarch64-linux-gnu cross-compilation) and bundles any non-system
                   shared libraries into lib/. Alternatively, --from-system collects
                   an already-installed dwg2dxf from PATH.

Usage:
  python3 scripts/fetch_cad.py --target windows-amd64 --out .cad
  python3 scripts/fetch_cad.py --target linux-amd64 --out .cad
  python3 scripts/fetch_cad.py --target linux-arm64 --out .cad
"""

import argparse
import os
from pathlib import Path
import platform
import re
import shutil
import struct
import subprocess
import tarfile
import tempfile
import urllib.request
from zipfile import ZipFile

USER_AGENT = "file-preview-release-builder/1.0"
DEFAULT_LIBREDWG_VERSION = "0.15"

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


def libredwg_version():
    return os.environ.get("LIBREDWG_VERSION", "").strip() or DEFAULT_LIBREDWG_VERSION


def resolve_windows_url():
    override = os.environ.get("LIBREDWG_WIN_URL", "").strip()
    if override:
        return override
    ver = libredwg_version()
    return f"https://github.com/LibreDWG/libredwg/releases/download/{ver}/libredwg-{ver}-win64.zip"


def resolve_source_url():
    override = os.environ.get("LIBREDWG_SRC_URL", "").strip()
    if override:
        return override
    ver = libredwg_version()
    return f"https://github.com/LibreDWG/libredwg/releases/download/{ver}/libredwg-{ver}.tar.xz"


def download_file(url, dest):
    print(f"Downloading {url} -> {dest}", flush=True)
    headers = {"User-Agent": USER_AGENT}
    token = os.environ.get("GITHUB_TOKEN", "").strip()
    if token and "github.com" in url:
        headers["Authorization"] = f"Bearer {token}"
    req = urllib.request.Request(url, headers=headers)
    with urllib.request.urlopen(req, timeout=300) as resp, dest.open("wb") as out:
        shutil.copyfileobj(resp, out, length=1024 * 1024)
    size_mb = dest.stat().st_size / (1024 * 1024)
    print(f"Downloaded {size_mb:.2f} MiB", flush=True)


def elf_architecture(path):
    with path.open("rb") as binary:
        header = binary.read(20)
        if len(header) == 20 and header[:4] == b"\x7fELF":
            endian = "<" if header[5] == 1 else ">"
            machine = struct.unpack(endian + "H", header[18:20])[0]
            return {62: "amd64", 183: "arm64"}.get(machine)
    return None


def windows_architecture(path):
    with path.open("rb") as binary:
        header = binary.read(64)
        if len(header) == 64 and header.startswith(b"MZ"):
            binary.seek(int.from_bytes(header[60:64], "little"))
            pe = binary.read(6)
            if pe.startswith(b"PE\0\0"):
                machine = int.from_bytes(pe[4:6], "little")
                return {0x8664: "amd64", 0xAA64: "arm64"}.get(machine)
    return None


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


def prepare_windows(out_root):
    target_dir = out_root / "windows-amd64"
    if target_dir.exists():
        shutil.rmtree(target_dir)
    url = resolve_windows_url()

    with tempfile.TemporaryDirectory(prefix="libredwg-win-") as tmp:
        tmp_path = Path(tmp).resolve()
        zip_path = tmp_path / "libredwg-win64.zip"
        extract_dir = tmp_path / "extracted"
        extract_dir.mkdir()

        download_file(url, zip_path)
        with ZipFile(zip_path) as zf:
            zf.extractall(extract_dir)

        hits = sorted(extract_dir.rglob("dwg2dxf.exe"))
        if not hits:
            raise SystemExit(f"dwg2dxf.exe not found inside {url}")
        dwg2dxf = hits[0]
        if windows_architecture(dwg2dxf) != "amd64":
            raise SystemExit(f"Unexpected PE architecture for {dwg2dxf}")

        dst_bin = target_dir / "bin"
        dst_bin.mkdir(parents=True, exist_ok=True)
        shutil.copy2(dwg2dxf, dst_bin / "dwg2dxf.exe")

        # Copy runtime DLLs alongside dwg2dxf.exe, skipping language-binding extensions
        # such as _LibreDWG.dll (Python SWIG module, ~10 MiB, unused by dwg2dxf.exe).
        copied_dlls = set()
        for dll in sorted(extract_dir.rglob("*.dll")):
            name_lower = dll.name.lower()
            if name_lower.startswith("_") or name_lower in copied_dlls:
                continue
            shutil.copy2(dll, dst_bin / dll.name)
            copied_dlls.add(name_lower)

        # Preserve license/copying notice if present, falling back to bundled GPLv3 text.
        for notice in sorted(extract_dir.rglob("*")):
            if notice.is_file() and notice.name.upper() in ("COPYING", "LICENSE", "LICENSE.TXT"):
                shutil.copy2(notice, target_dir / "COPYING")
                break
        ensure_gpl_notice(target_dir)

        print(f"Copied dwg2dxf.exe + {len(copied_dlls)} DLL(s) -> {dst_bin}", flush=True)
        if platform.system().lower() == "windows":
            res = subprocess.run([str(dst_bin / "dwg2dxf.exe"), "--version"], capture_output=True, text=True, check=True)
            out_line = (res.stdout or res.stderr).strip().splitlines()[0]
            print(f"Verified: {out_line}", flush=True)

    print(f"Ready: {target_dir}", flush=True)


def ensure_gpl_notice(target_dir):
    copying = target_dir / "COPYING"
    if not copying.is_file():
        repo_gpl = Path(__file__).resolve().parent / "release" / "LICENSES" / "GPL-3.0.txt"
        if repo_gpl.is_file():
            shutil.copy2(repo_gpl, copying)
    ver = libredwg_version()
    src_url = resolve_source_url()
    offer = (
        f"GNU LibreDWG {ver} (dwg2dxf)\n"
        f"License: GNU General Public License v3.0 or later (see COPYING)\n"
        f"Corresponding Source Tarball: {src_url}\n"
        f"See also THIRD_PARTY_NOTICES.txt in the release root for the written source code offer.\n"
    )
    (target_dir / "SOURCE_OFFER.txt").write_text(offer, encoding="utf-8")


def collect_linux_shared_libs(binary_path, dst_lib, arch):
    if host_linux_arch() != arch:
        # Cross-compiled binaries cannot be inspected with host ldd; check dynamic deps via readelf.
        readelf = shutil.which("aarch64-linux-gnu-readelf") or shutil.which("readelf")
        if not readelf:
            return []
        out = subprocess.check_output([readelf, "-d", str(binary_path)], text=True)
        needed = re.findall(r"\(NEEDED\)\s+Shared library:\s+\[([^\]]+)\]", out)
        non_sys = [lib for lib in needed if not is_linux_system_lib(lib)]
        if non_sys:
            print(f"Note: cross-compiled {binary_path.name} references non-system libs: {non_sys}", flush=True)
            sysroot_dirs = [
                Path("/usr/aarch64-linux-gnu/lib"),
                Path("/usr/lib/aarch64-linux-gnu"),
            ]
            copied = []
            for soname in non_sys:
                for root in sysroot_dirs:
                    cand = root / soname
                    if cand.is_file():
                        shutil.copy2(cand.resolve(), dst_lib / soname)
                        copied.append(soname)
                        break
            return copied
        return []

    ldd_out = subprocess.check_output(["ldd", str(binary_path)], text=True)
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
        shutil.copy2(lib_path.resolve(), dst_lib / soname)
        copied_libs.append(soname)
    return copied_libs


def prepare_linux_from_system(out_root, arch):
    if platform.system().lower() != "linux" or host_linux_arch() != arch:
        raise SystemExit(f"--from-system for linux-{arch} must run on a Linux {arch} host.")
    dwg2dxf_path = shutil.which("dwg2dxf")
    if not dwg2dxf_path:
        raise SystemExit("dwg2dxf not found on PATH.")
    src_bin = Path(dwg2dxf_path).resolve()
    if elf_architecture(src_bin) != arch:
        raise SystemExit(f"System dwg2dxf ELF arch does not match {arch}: {src_bin}")

    target_dir = out_root / f"linux-{arch}"
    if target_dir.exists():
        shutil.rmtree(target_dir)
    dst_bin = target_dir / "bin"
    dst_lib = target_dir / "lib"
    dst_bin.mkdir(parents=True, exist_ok=True)
    dst_lib.mkdir(parents=True, exist_ok=True)

    shutil.copy2(src_bin, dst_bin / "dwg2dxf")
    os.chmod(dst_bin / "dwg2dxf", 0o755)
    copied = collect_linux_shared_libs(src_bin, dst_lib, arch)
    ensure_gpl_notice(target_dir)
    print(f"Copied dwg2dxf + {len(copied)} shared lib(s) -> {target_dir}", flush=True)
    verify_linux_binary(dst_bin / "dwg2dxf", dst_lib, arch)


def prepare_linux_from_source(out_root, arch):
    if platform.system().lower() != "linux":
        raise SystemExit(f"linux-{arch} dwg2dxf source build must run on a Linux host/container.")
    host_arch = host_linux_arch()
    cross = host_arch != arch
    if cross and not (host_arch == "amd64" and arch == "arm64"):
        raise SystemExit(f"Unsupported cross-compilation: host={host_arch}, target={arch}")

    url = resolve_source_url()
    target_dir = out_root / f"linux-{arch}"
    if target_dir.exists():
        shutil.rmtree(target_dir)

    with tempfile.TemporaryDirectory(prefix=f"libredwg-linux-{arch}-") as tmp:
        tmp_path = Path(tmp).resolve()
        tar_path = tmp_path / "libredwg.tar.xz"
        download_file(url, tar_path)

        with tarfile.open(tar_path, "r:*") as tf:
            tf.extractall(tmp_path)

        src_dirs = [p for p in tmp_path.iterdir() if p.is_dir() and (p / "configure").is_file()]
        if not src_dirs:
            raise SystemExit(f"Could not locate extracted LibreDWG configure script in {url}")
        src_dir = src_dirs[0]

        configure_cmd = [
            "./configure",
            "--disable-bindings",
            "--disable-python",
            "--disable-shared",
            "--enable-static",
            "--disable-docs",
            "--without-pcre2",
            "--disable-debug",
            "--disable-werror",
        ]
        env = dict(os.environ)
        env["CFLAGS"] = (env.get("CFLAGS", "") + " -O2").strip()
        if cross:
            cc = shutil.which("aarch64-linux-gnu-gcc")
            if not cc:
                raise SystemExit("Cross-compiling linux-arm64 requires aarch64-linux-gnu-gcc (install gcc-aarch64-linux-gnu).")
            configure_cmd.extend(["--host=aarch64-linux-gnu", f"CC={cc}"])
            env["CC"] = cc
            # Avoid AC_FUNC_MALLOC / AC_FUNC_REALLOC cross-compile rpl_malloc issues.
            env["ac_cv_func_malloc_0_nonnull"] = "yes"
            env["ac_cv_func_realloc_0_nonnull"] = "yes"

        jobs = str(max(1, os.cpu_count() or 2))
        print(f"Configuring LibreDWG for linux-{arch} (cross={cross})...", flush=True)
        subprocess.run(configure_cmd, cwd=src_dir, env=env, check=True)
        print(f"Building libredwg + dwg2dxf (-j{jobs})...", flush=True)
        subprocess.run(["make", f"-j{jobs}", "-C", "src"], cwd=src_dir, env=env, check=True)
        subprocess.run(["make", f"-j{jobs}", "-C", "programs", "dwg2dxf"], cwd=src_dir, env=env, check=True)

        built = src_dir / "programs" / "dwg2dxf"
        if not built.is_file():
            raise SystemExit(f"Build succeeded but {built} was not found")

        strip_tool = "aarch64-linux-gnu-strip" if cross else "strip"
        if shutil.which(strip_tool):
            subprocess.run([strip_tool, str(built)], check=False)

        got_arch = elf_architecture(built)
        if got_arch != arch:
            raise SystemExit(f"Built dwg2dxf ELF arch ({got_arch}) does not match target linux-{arch}")

        dst_bin = target_dir / "bin"
        dst_lib = target_dir / "lib"
        dst_bin.mkdir(parents=True, exist_ok=True)
        dst_lib.mkdir(parents=True, exist_ok=True)
        shutil.copy2(built, dst_bin / "dwg2dxf")
        os.chmod(dst_bin / "dwg2dxf", 0o755)

        copied = collect_linux_shared_libs(built, dst_lib, arch)
        if not copied:
            # Remove empty lib/ directory when statically self-contained.
            dst_lib.rmdir()
        if (src_dir / "COPYING").is_file():
            shutil.copy2(src_dir / "COPYING", target_dir / "COPYING")
        ensure_gpl_notice(target_dir)

        size_mb = (dst_bin / "dwg2dxf").stat().st_size / (1024 * 1024)
        print(f"Built dwg2dxf ({size_mb:.2f} MiB) + {len(copied)} shared lib(s) -> {target_dir}", flush=True)
        verify_linux_binary(dst_bin / "dwg2dxf", dst_lib if dst_lib.is_dir() else None, arch)


def verify_linux_binary(bin_path, lib_dir, arch):
    if host_linux_arch() != arch:
        print(f"Verified ELF header ({arch}): {bin_path}", flush=True)
        return
    env = dict(os.environ)
    if lib_dir is not None and lib_dir.is_dir():
        env["LD_LIBRARY_PATH"] = str(lib_dir)
    res = subprocess.run([str(bin_path), "--version"], env=env, capture_output=True, text=True, check=True)
    out_line = (res.stdout or res.stderr).strip().splitlines()[0]
    print(f"Verified: {out_line}", flush=True)


def main():
    parser = argparse.ArgumentParser(description="Prepare portable LibreDWG (dwg2dxf) runtime for packaging.")
    parser.add_argument("--target", choices=("windows-amd64", "linux-amd64", "linux-arm64"), required=True)
    parser.add_argument("--out", type=Path, required=True, help="cad-root output dir (creates <out>/<target>)")
    parser.add_argument("--from-system", action="store_true", help="collect host-installed dwg2dxf instead of building from source (Linux only)")
    args = parser.parse_args()

    out_root = args.out.resolve()
    out_root.mkdir(parents=True, exist_ok=True)
    if args.target == "windows-amd64":
        prepare_windows(out_root)
    else:
        _, arch = args.target.split("-", 1)
        if args.from_system:
            prepare_linux_from_system(out_root, arch)
        else:
            prepare_linux_from_source(out_root, arch)


if __name__ == "__main__":
    main()
