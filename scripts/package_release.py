#!/usr/bin/env python3

import argparse
from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import re
import stat
import struct
import subprocess
import tempfile
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo

ROOT = Path(__file__).resolve().parents[1]
RELEASE = ROOT / "scripts" / "release"
TARGETS = tuple(
    f"{system}-{arch}"
    for system in ("windows", "linux", "darwin")
    for arch in ("amd64", "arm64")
)
PDF_DIRECTORIES = ("build", "cmaps", "iccs", "standard_fonts", "wasm", "web")
REQUIRED_REGISTRY = ("writer.xcd", "calc.xcd", "impress.xcd")
FONT_EXTENSIONS = {".ttf", ".otf", ".ttc", ".otc", ".pfb", ".pfa"}


def is_junk_file(path):
    name = path.name
    return name == ".DS_Store" or name.startswith("._") or name == "Thumbs.db"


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


def elf_architecture(path):
    with path.open("rb") as binary:
        header = binary.read(20)
        if len(header) == 20 and header[:4] == b"\x7fELF":
            endian = "<" if header[5] == 1 else ">"
            machine = struct.unpack(endian + "H", header[18:20])[0]
            return {62: "amd64", 183: "arm64"}.get(machine)
    return None


def macho_architectures(path):
    cpu_map = {0x01000007: "amd64", 0x0100000C: "arm64"}
    with path.open("rb") as binary:
        head = binary.read(8)
        if len(head) < 8:
            return set()
        magic_be = struct.unpack(">I", head[:4])[0]
        magic_le = struct.unpack("<I", head[:4])[0]
        if magic_le in (0xFEEDFACF, 0xFEEDFACE):
            cpu = struct.unpack("<I", head[4:8])[0]
            arch = cpu_map.get(cpu)
            return {arch} if arch else set()
        if magic_be in (0xFEEDFACF, 0xFEEDFACE):
            cpu = struct.unpack(">I", head[4:8])[0]
            arch = cpu_map.get(cpu)
            return {arch} if arch else set()
        if magic_be in (0xCAFEBABE, 0xCAFEBABF):
            nfat = struct.unpack(">I", head[4:8])[0]
            stride = 20 if magic_be == 0xCAFEBABE else 32
            found = set()
            for _ in range(min(nfat, 16)):
                entry = binary.read(stride)
                if len(entry) < 4:
                    break
                cpu = struct.unpack(">I", entry[:4])[0]
                arch = cpu_map.get(cpu)
                if arch:
                    found.add(arch)
            return found
    return set()


def has_registry_files(registry_dir):
    return all((registry_dir / name).is_file() for name in REQUIRED_REGISTRY)


def libreoffice_runtime(staging, target):
    runtime = (staging / target).resolve()
    system, architecture = target.split("-", 1)
    if not runtime.is_dir():
        raise SystemExit(
            f"Missing LibreOffice runtime for {target}: {runtime}\n"
            f"Place the extracted LibreOffice runtime in {runtime}, or pass --without-libreoffice for a lite package."
        )

    if system == "windows":
        for office in (runtime / "App/libreoffice", runtime):
            entry = office / "program/soffice.com"
            if not entry.is_file():
                continue
            if not has_registry_files(office / "share/registry"):
                raise SystemExit(f"Incomplete LibreOffice runtime for {target}: {office}")
            if windows_architecture(entry) != architecture:
                raise SystemExit(f"LibreOffice binary does not match {target}: {entry}")
            return runtime
        raise SystemExit(f"Missing Windows LibreOffice Portable (program/soffice.com) in {runtime}")

    if system == "darwin":
        for app_contents in (runtime / "LibreOffice.app/Contents", runtime / "Contents"):
            entry = app_contents / "MacOS/soffice"
            if not entry.is_file():
                continue
            if not has_registry_files(app_contents / "Resources/registry"):
                raise SystemExit(f"Incomplete macOS LibreOffice.app for {target}: {app_contents}")
            arches = macho_architectures(entry)
            if architecture not in arches:
                raise SystemExit(f"LibreOffice binary ({sorted(arches)}) does not match {target}: {entry}")
            return runtime
        raise SystemExit(f"Missing macOS LibreOffice.app (Contents/MacOS/soffice) in {runtime}")

    if system == "linux":
        candidates = [
            runtime,
            runtime / "usr/lib/libreoffice",
            runtime / "usr/lib64/libreoffice",
            *sorted(runtime.glob("opt/libreoffice*")),
        ]
        for office in candidates:
            entry = office / "program/soffice"
            if not entry.is_file():
                continue
            if not has_registry_files(office / "share/registry"):
                raise SystemExit(f"Incomplete Linux LibreOffice runtime for {target}: {office}")
            elf_target = office / "program/soffice.bin"
            if not elf_target.is_file():
                elf_target = entry
            got_arch = elf_architecture(elf_target)
            if got_arch != architecture:
                raise SystemExit(f"LibreOffice ELF binary ({got_arch}) does not match {target}: {elf_target}")
            return runtime
        raise SystemExit(f"Missing Linux LibreOffice runtime (program/soffice + share/registry) in {runtime}")

    raise SystemExit(f"Unsupported target: {target}")


def poppler_runtime(staging, target, required=False):
    runtime = (staging / target).resolve()
    system, architecture = target.split("-", 1)
    if not runtime.is_dir():
        if required:
            raise SystemExit(
                f"Missing Poppler runtime for {target}: {runtime}\n"
                f"Run scripts/fetch_poppler.py --target {target} --out {staging}, or pass --without-poppler."
            )
        return None

    if system == "windows":
        for rel in ("Library/bin/pdftoppm.exe", "bin/pdftoppm.exe", "pdftoppm.exe"):
            entry = runtime / rel
            if not entry.is_file():
                continue
            if windows_architecture(entry) != architecture:
                raise SystemExit(f"Poppler binary does not match {target}: {entry}")
            return runtime
        raise SystemExit(f"Missing Windows pdftoppm.exe in {runtime}")

    if system == "darwin":
        for rel in ("bin/pdftoppm", "pdftoppm"):
            entry = runtime / rel
            if not entry.is_file():
                continue
            arches = macho_architectures(entry)
            if architecture not in arches:
                raise SystemExit(f"Poppler binary ({sorted(arches)}) does not match {target}: {entry}")
            return runtime
        raise SystemExit(f"Missing macOS pdftoppm in {runtime}")

    if system == "linux":
        for rel in ("bin/pdftoppm", "usr/bin/pdftoppm", "pdftoppm"):
            entry = runtime / rel
            if not entry.is_file():
                continue
            got_arch = elf_architecture(entry)
            if got_arch != architecture:
                raise SystemExit(f"Poppler ELF binary ({got_arch}) does not match {target}: {entry}")
            return runtime
        raise SystemExit(f"Missing Linux pdftoppm in {runtime}")

    raise SystemExit(f"Unsupported target: {target}")


def cad_runtime(staging, target, required=False):
    runtime = (staging / target).resolve()
    system, architecture = target.split("-", 1)
    if not runtime.is_dir():
        if required:
            raise SystemExit(
                f"Missing CAD (dwg2dxf) runtime for {target}: {runtime}\n"
                f"Run scripts/fetch_cad.py --target {target} --out {staging}, or pass --without-cad."
            )
        return None

    if system == "windows":
        for rel in ("bin/dwg2dxf.exe", "dwg2dxf.exe"):
            entry = runtime / rel
            if not entry.is_file():
                continue
            if windows_architecture(entry) != architecture:
                raise SystemExit(f"CAD dwg2dxf binary does not match {target}: {entry}")
            return runtime
        raise SystemExit(f"Missing Windows dwg2dxf.exe in {runtime}")

    if system == "darwin":
        for rel in ("bin/dwg2dxf", "dwg2dxf"):
            entry = runtime / rel
            if not entry.is_file():
                continue
            arches = macho_architectures(entry)
            if architecture not in arches:
                raise SystemExit(f"CAD dwg2dxf binary ({sorted(arches)}) does not match {target}: {entry}")
            return runtime
        raise SystemExit(f"Missing macOS dwg2dxf in {runtime}")

    if system == "linux":
        for rel in ("bin/dwg2dxf", "usr/bin/dwg2dxf", "dwg2dxf"):
            entry = runtime / rel
            if not entry.is_file():
                continue
            got_arch = elf_architecture(entry)
            if got_arch != architecture:
                raise SystemExit(f"CAD dwg2dxf ELF binary ({got_arch}) does not match {target}: {entry}")
            return runtime
        raise SystemExit(f"Missing Linux dwg2dxf in {runtime}")

    raise SystemExit(f"Unsupported target: {target}")


def write_directory_tree(archive, source_dir, prefix):
    source_dir = source_dir.resolve()
    for path in sorted(source_dir.rglob("*")):
        if is_junk_file(path):
            continue
        member_name = f"{prefix}/{path.relative_to(source_dir).as_posix()}"
        if path.is_symlink():
            target = os.readlink(path)
            if Path(target).is_absolute():
                raise SystemExit(f"Symlink escapes {prefix}: {path} -> {target}")
            resolved = (path.parent / target).resolve()
            if not resolved.is_relative_to(source_dir):
                raise SystemExit(f"Symlink escapes {prefix}: {path} -> {target}")
            member = ZipInfo(member_name)
            member.create_system = 3
            member.external_attr = path.lstat().st_mode << 16
            archive.writestr(member, target)
        elif path.is_file():
            archive.write(path, member_name)


def collect_bundled_fonts(fonts_dir):
    if fonts_dir is None or not fonts_dir.is_dir():
        return []
    resolved = fonts_dir.resolve()
    files = []
    for path in sorted(resolved.rglob("*")):
        if is_junk_file(path) or not path.is_file():
            continue
        if path.suffix.lower() in FONT_EXTENSIONS or path.name.upper().startswith(("LICENSE", "OFL", "NOTICE")):
            files.append((path, f"fonts/{path.relative_to(resolved).as_posix()}"))
    return files


def pdf_assets():
    root = (ROOT / "frontend/node_modules/pdfjs-dist").resolve()
    for name in ("build/pdf.min.mjs", "build/pdf.worker.min.mjs", "web/pdf_viewer.css", "LICENSE"):
        if not (root / name).is_file():
            raise SystemExit("PDF.js assets missing. Run pnpm --dir frontend install --frozen-lockfile first.")
    paths = [root / "LICENSE"]
    for name in PDF_DIRECTORIES:
        paths.extend(path for path in sorted((root / name).rglob("*")) if path.is_file())
    return [(path, f"pdfjs/{path.relative_to(root).as_posix()}") for path in paths]


def write_launcher(archive, name, windows):
    source = RELEASE / ("start.cmd" if windows else "start.sh")
    contents = source.read_text(encoding="utf-8")
    if windows:
        contents = contents.replace("\n", "\r\n")
    member = ZipInfo(name)
    member.create_system = 3
    member.compress_type = ZIP_DEFLATED
    member.external_attr = (stat.S_IFREG | 0o755) << 16
    archive.writestr(member, contents.encode())


def resolve_version(explicit):
    if explicit and explicit.strip():
        return explicit.strip()
    env_ver = os.environ.get("PREVIEW_VERSION", "").strip()
    if env_ver:
        return env_ver
    for cmd in (
        ["git", "describe", "--tags", "--exact-match"],
        ["git", "describe", "--tags", "--always"],
    ):
        res = subprocess.run(cmd, cwd=ROOT, capture_output=True, text=True)
        if res.returncode == 0 and res.stdout.strip():
            return res.stdout.strip()
    return "dev"


def package(target, destination, assets, runtime, poppler_dir, cad_dir, font_files, lite, version):
    system, arch = target.split("-", 1)
    windows = system == "windows"
    executable = "file-preview.exe" if windows else "file-preview"
    launcher = {"windows": "start.cmd", "linux": "start.sh", "darwin": "start.command"}[system]
    suffix = "-lite" if lite else ""
    archive_name = f"file-preview-{target}{suffix}.zip"

    with tempfile.TemporaryDirectory(prefix=".build-", dir=destination) as folder:
        staging = Path(folder)
        binary = staging / executable
        ldflags = f"-s -w -X main.buildVersion={version} -X main.packagedBuild=true"
        subprocess.run(
            ["go", "build", "-trimpath", "-ldflags", ldflags, "-o", str(binary), "./backend/cmd/file-preview"],
            cwd=ROOT, env={**os.environ, "GOOS": system, "GOARCH": arch, "CGO_ENABLED": "0"},
            check=True,
        )
        package_file = staging / archive_name
        docs_html = ROOT / "docs" / "api-docs.html"
        license_file = ROOT / "LICENSE"
        with ZipFile(package_file, "w", compression=ZIP_DEFLATED, compresslevel=3) as archive:
            archive.write(binary, executable)
            archive.write(RELEASE / "config.json", "config.json")
            archive.write(RELEASE / "README.txt", "README.txt")
            if license_file.is_file():
                archive.write(license_file, "LICENSE")
            notices = RELEASE / "THIRD_PARTY_NOTICES.txt"
            if notices.is_file():
                archive.write(notices, "THIRD_PARTY_NOTICES.txt")
            archive.write(docs_html, "api-docs.html")
            write_launcher(archive, launcher, windows)
            for path, name in assets:
                archive.write(path, name)
            if runtime is not None:
                write_directory_tree(archive, runtime, "libreoffice")
            if poppler_dir is not None:
                write_directory_tree(archive, poppler_dir, "poppler")
            if cad_dir is not None:
                write_directory_tree(archive, cad_dir, "cad")
                if not (cad_dir / "COPYING").is_file():
                    gpl_fallback = RELEASE / "LICENSES" / "GPL-3.0.txt"
                    if gpl_fallback.is_file():
                        archive.write(gpl_fallback, "cad/COPYING")
            if font_files and system != "windows":
                for path, name in font_files:
                    archive.write(path, name)
        package_file.replace(destination / archive_name)
    print(destination / archive_name, flush=True)


def main():
    parser = argparse.ArgumentParser(description="Build offline portable file-preview ZIPs.")
    parser.add_argument("--target", choices=TARGETS, action="append", help="repeat to choose targets; default: all")
    parser.add_argument("--output", type=Path, default=ROOT / "dist", help="output directory")
    parser.add_argument("--libreoffice-root", type=Path, default=ROOT / ".libreoffice",
                        help="directory containing an extracted LibreOffice runtime per target (<root>/<os>-<arch>)")
    parser.add_argument("--poppler-root", type=Path, default=ROOT / ".poppler",
                        help="optional directory containing a portable Poppler (pdftoppm) runtime per target (<root>/<os>-<arch>)")
    parser.add_argument("--cad-root", type=Path, default=ROOT / ".cad",
                        help="optional directory containing a portable LibreDWG (dwg2dxf) runtime per target (<root>/<os>-<arch>)")
    parser.add_argument("--fonts-dir", type=Path, default=ROOT / ".libreoffice/fonts",
                        help="optional directory of open-source CJK fonts to bundle into fonts/ for Linux/macOS offline packages")
    parser.add_argument("--without-libreoffice", action="store_true",
                        help="build lightweight upgrade ZIPs without bundling LibreOffice (-lite.zip)")
    parser.add_argument("--without-poppler", action="store_true",
                        help="do not bundle Poppler (pdftoppm) even if present in --poppler-root")
    parser.add_argument("--require-poppler", action="store_true",
                        help="fail if a target is missing its portable Poppler directory in --poppler-root")
    parser.add_argument("--without-cad", action="store_true",
                        help="do not bundle LibreDWG (dwg2dxf) even if present in --cad-root")
    parser.add_argument("--require-cad", action="store_true",
                        help="fail if a target is missing its portable CAD (dwg2dxf) directory in --cad-root")
    parser.add_argument("--version", default="",
                        help="version string embedded into file-preview (default: PREVIEW_VERSION or git tag)")
    options = parser.parse_args()
    version = resolve_version(options.version)
    destination = options.output.resolve()
    destination.mkdir(parents=True, exist_ok=True)
    if not (ROOT / "docs" / "api-docs.html").is_file():
        raise SystemExit("Missing docs/api-docs.html required for release packaging.")
    assets = pdf_assets()
    targets = tuple(dict.fromkeys(options.target or TARGETS))
    runtimes = {}
    popplers = {}
    cads = {}
    font_files = []
    if not options.without_libreoffice:
        lo_root = options.libreoffice_root.resolve()
        runtimes = {target: libreoffice_runtime(lo_root, target) for target in targets}
        font_files = collect_bundled_fonts(options.fonts_dir)
    if not options.without_poppler:
        poppler_root = options.poppler_root.resolve()
        popplers = {
            target: poppler_runtime(poppler_root, target, required=options.require_poppler)
            for target in targets
        }
    if not options.without_cad:
        cad_root = options.cad_root.resolve()
        cads = {
            target: cad_runtime(cad_root, target, required=options.require_cad)
            for target in targets
        }
    with ThreadPoolExecutor(max_workers=min(2, len(targets))) as workers:
        futures = [
            workers.submit(
                package, target, destination, assets,
                runtimes.get(target), popplers.get(target), cads.get(target),
                font_files, options.without_libreoffice, version,
            )
            for target in targets
        ]
        for future in futures:
            future.result()


if __name__ == "__main__":
    main()
