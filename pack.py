"""Упаковка .app в zip с правами на запуск (macOS «Архиватор» их сохраняет): pack.py <путь .app> <zip>."""
import os, stat, sys, zipfile

app, out = sys.argv[1], sys.argv[2]
base = os.path.dirname(os.path.abspath(app))
with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED, compresslevel=9) as z:
    for root, dirs, files in os.walk(app):
        dirs.sort()
        rel = os.path.relpath(root, base)
        zi = zipfile.ZipInfo(rel + "/")
        zi.external_attr = (stat.S_IFDIR | 0o755) << 16 | 0x10
        zi.create_system = 3
        z.writestr(zi, b"")
        for f in sorted(files):
            p = os.path.join(root, f)
            zi = zipfile.ZipInfo(os.path.relpath(p, base))
            mode = 0o755 if os.access(p, os.X_OK) else 0o644
            zi.external_attr = (stat.S_IFREG | mode) << 16
            zi.create_system = 3
            zi.compress_type = zipfile.ZIP_DEFLATED
            with open(p, "rb") as fh:
                z.writestr(zi, fh.read())
