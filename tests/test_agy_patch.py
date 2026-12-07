import contextlib
import importlib.machinery
import importlib.util
import io
import os
from pathlib import Path
import struct
import tempfile
import unittest
from unittest import mock


SCRIPT = Path(__file__).resolve().parents[1] / "antigravity" / "agy-patch"


def load_agy_patch():
    loader = importlib.machinery.SourceFileLoader("agy_patch", str(SCRIPT))
    spec = importlib.util.spec_from_loader("agy_patch", loader)
    assert spec is not None
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


def build_pe_binary(
    payload: bytes,
    *,
    pe32_plus: bool = True,
    checksum: int = 0x12345678,
    cert_blob: bytes = b"",
) -> bytes:
    pe_off = 0x80
    opt_hdr_size = 240 if pe32_plus else 224
    header_size = pe_off + 24 + opt_hdr_size
    buf = bytearray(header_size)

    buf[0:2] = b"MZ"
    struct.pack_into("<I", buf, 0x3C, pe_off)
    buf[pe_off : pe_off + 4] = b"PE\x00\x00"
    struct.pack_into("<H", buf, pe_off + 20, opt_hdr_size)

    opt_off = pe_off + 24
    opt_magic = 0x20B if pe32_plus else 0x10B
    struct.pack_into("<H", buf, opt_off, opt_magic)
    struct.pack_into("<I", buf, opt_off + 64, checksum)

    num_rva_off = opt_off + (108 if pe32_plus else 92)
    data_dir_off = opt_off + (112 if pe32_plus else 96)
    struct.pack_into("<I", buf, num_rva_off, 16)

    buf.extend(payload)
    if cert_blob:
        cert_offset = len(buf)
        buf.extend(cert_blob)
        sec_dir_off = data_dir_off + 4 * 8
        struct.pack_into("<II", buf, sec_dir_off, cert_offset, len(cert_blob))

    return bytes(buf)


class AgyPatchTests(unittest.TestCase):
    def setUp(self):
        self.mod = load_agy_patch()
        self.tmp = tempfile.TemporaryDirectory(prefix="agy-patch-test-")
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)

    def test_strip_pe_authenticode_pe32_plus_and_pe32(self):
        payload = b"prefix ineligible middle https_proxy suffix"
        cert = b"FAKE-PKCS7-SIGNATURE-BLOB" * 4

        for pe32_plus in (True, False):
            with self.subTest(pe32_plus=pe32_plus):
                raw = build_pe_binary(payload, pe32_plus=pe32_plus, checksum=0x0F147F24, cert_blob=cert)
                stripped, did_strip = self.mod.strip_pe_authenticode(raw)

                self.assertTrue(did_strip)
                self.assertEqual(len(stripped), len(raw))
                self.assertEqual(stripped[-len(cert) :], b"\x00" * len(cert))
                self.assertTrue(stripped[: -len(cert)].endswith(payload))

                pe_off = struct.unpack_from("<I", stripped, 0x3C)[0]
                opt_off = pe_off + 24
                self.assertEqual(struct.unpack_from("<I", stripped, opt_off + 64)[0], 0)
                data_dir_off = opt_off + (112 if pe32_plus else 96)
                sec_off, sec_size = struct.unpack_from("<II", stripped, data_dir_off + 4 * 8)
                self.assertEqual((sec_off, sec_size), (0, 0))

    def test_strip_pe_authenticode_noop_for_unsigned_pe_and_elf(self):
        unsigned_pe = build_pe_binary(b"ineligible https_proxy", checksum=0, cert_blob=b"")
        out_pe, stripped_pe = self.mod.strip_pe_authenticode(unsigned_pe)
        self.assertFalse(stripped_pe)
        self.assertEqual(out_pe, unsigned_pe)

        elf = b"\x7fELF" + b"\x00" * 64 + b"ineligible https_proxy"
        out_elf, stripped_elf = self.mod.strip_pe_authenticode(elf)
        self.assertFalse(stripped_elf)
        self.assertEqual(out_elf, elf)

    def test_main_patches_signed_pe_preserves_backup_and_is_idempotent(self):
        payload = b"a ineligible b ineligible c https_proxy d"
        cert = b"CERT" * 16
        raw = build_pe_binary(payload, pe32_plus=True, checksum=0xABCDEF01, cert_blob=cert)
        target = self.root / "agy.exe"
        target.write_bytes(raw)
        backup_dir = self.root / "backups"

        with mock.patch.object(self.mod, "BACKUP_DIR", backup_dir):
            out = io.StringIO()
            with contextlib.redirect_stdout(out):
                rc = self.mod.main([str(target)])
            self.assertEqual(rc, 0)
            self.assertIn("authenticode=stripped", out.getvalue())

            patched = target.read_bytes()
            self.assertEqual(len(patched), len(raw))
            self.assertEqual(patched[-len(cert) :], b"\x00" * len(cert))
            self.assertEqual(self.mod.inspect_bytes(patched), {
                "ineligible": 0,
                "inexigible": 2,
                "https_proxy": 0,
                "AG_LS_PROXY": 1,
            })

            backups = list(backup_dir.glob("agy.exe-*.orig"))
            self.assertEqual(len(backups), 1)
            self.assertEqual(backups[0].read_bytes(), raw)

            check_out = io.StringIO()
            with contextlib.redirect_stdout(check_out):
                self.assertEqual(self.mod.main(["--check", str(target)]), 0)
            self.assertIn("patched", check_out.getvalue())

            again_out = io.StringIO()
            with contextlib.redirect_stdout(again_out):
                self.assertEqual(self.mod.main([str(target)]), 0)
            self.assertIn("already patched", again_out.getvalue())
            self.assertEqual(target.read_bytes(), patched)

    def test_default_target_windows_prefers_localappdata_then_which(self):
        local_appdata = self.root / "LocalAppData"
        installed = local_appdata / "agy" / "bin" / "agy.exe"
        installed.parent.mkdir(parents=True)
        installed.write_bytes(b"stub")

        with (
            mock.patch.object(self.mod.sys, "platform", "win32"),
            mock.patch.dict(os.environ, {"LOCALAPPDATA": str(local_appdata)}, clear=False),
            mock.patch.object(self.mod.shutil, "which", return_value=None),
        ):
            self.assertEqual(self.mod.default_target(), installed)

        installed.unlink()
        custom = self.root / "custom" / "agy.exe"
        custom.parent.mkdir(parents=True)
        custom.write_bytes(b"stub")

        with (
            mock.patch.object(self.mod.sys, "platform", "win32"),
            mock.patch.dict(os.environ, {"LOCALAPPDATA": str(local_appdata)}, clear=False),
            mock.patch.object(self.mod.shutil, "which", return_value=str(custom)),
        ):
            self.assertEqual(self.mod.default_target(), custom)

        custom.unlink()
        with (
            mock.patch.object(self.mod.sys, "platform", "win32"),
            mock.patch.dict(os.environ, {"LOCALAPPDATA": str(local_appdata)}, clear=False),
            mock.patch.object(self.mod.shutil, "which", return_value=None),
        ):
            self.assertEqual(self.mod.default_target(), installed)

    def test_post_patch_windows_removes_zone_identifier(self):
        target = self.root / "agy.exe"
        target.write_bytes(b"stub")

        with (
            mock.patch.object(self.mod.sys, "platform", "win32"),
            mock.patch.object(self.mod.os, "unlink", side_effect=FileNotFoundError) as unlink_mock,
        ):
            self.mod.post_patch_windows(target)
            unlink_mock.assert_called_once_with(f"{target}:Zone.Identifier")

    def test_main_windows_locked_binary_reports_friendly_error_and_cleans_tmp(self):
        raw = build_pe_binary(b"ineligible https_proxy", checksum=0, cert_blob=b"")
        target = self.root / "agy.exe"
        target.write_bytes(raw)

        err = io.StringIO()
        with (
            mock.patch.object(self.mod.sys, "platform", "win32"),
            mock.patch.object(self.mod.os, "replace", side_effect=PermissionError("Access is denied")),
            contextlib.redirect_stderr(err),
        ):
            rc = self.mod.main(["--no-backup", str(target)])

        self.assertEqual(rc, 1)
        self.assertIn("close any running agy.exe processes", err.getvalue())
        self.assertEqual(list(self.root.glob(".agy.exe.patch-*")), [])


if __name__ == "__main__":
    unittest.main()
