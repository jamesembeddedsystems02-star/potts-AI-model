"""Copy an APK, storing resources.arsc uncompressed and 4-byte aligned, as Android 11+ requires."""
import sys, zipfile
src, dst = sys.argv[1:3]
with zipfile.ZipFile(src) as i, zipfile.ZipFile(dst, "w") as o:
    for n in sorted(i.namelist(), key=lambda n: n != "resources.arsc"):
        z = zipfile.ZipInfo(n, (2026, 1, 1, 0, 0, 0))
        z.external_attr = 0o644 << 16
        z.compress_type = zipfile.ZIP_STORED if n == "resources.arsc" else zipfile.ZIP_DEFLATED
        if n == "resources.arsc":
            pad = -(o.fp.tell() + 30 + len(n)) % 4
            z.extra = b"\0" * pad if pad == 0 else (b"\x35\xd9" + (pad + 4 - 4).to_bytes(2, "little") + b"\0" * pad)
        o.writestr(z, i.read(n))
