"""Sign an APK with APK Signature Scheme v2 (Android 7+). Makes signing/potts.pem on first use: keep it, updates need the same key."""
import datetime, hashlib, os, struct, sys
from cryptography import x509
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import padding, rsa
src, dst = sys.argv[1:3]
KEY = os.path.join(os.path.dirname(__file__), "..", "signing", "potts.pem")
if not os.path.exists(KEY):
    k = rsa.generate_private_key(65537, 3072)
    n = x509.Name([x509.NameAttribute(x509.NameOID.COMMON_NAME, "Potts")])
    now = datetime.datetime(2026, 1, 1)
    c = x509.CertificateBuilder().subject_name(n).issuer_name(n).public_key(k.public_key()).serial_number(x509.random_serial_number()).not_valid_before(now).not_valid_after(now + datetime.timedelta(days=11000)).sign(k, hashes.SHA256())
    fd = os.open(KEY, os.O_CREAT | os.O_WRONLY, 0o600)
    os.write(fd, k.private_bytes(serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8, serialization.NoEncryption()) + c.public_bytes(serialization.Encoding.PEM))
    os.close(fd)
pem = open(KEY, "rb").read()
key = serialization.load_pem_private_key(pem, None)
cert = x509.load_pem_x509_certificate(pem)
lp = lambda b: struct.pack("<I", len(b)) + b
d = open(src, "rb").read()
e = d.rfind(b"PK\x05\x06")
cd = struct.unpack_from("<I", d, e + 16)[0]
parts, chunks = [d[:cd], d[cd:e], d[e:]], []
for p in parts:
    for i in range(0, len(p), 1 << 20):
        c = p[i:i + (1 << 20)]
        chunks.append(hashlib.sha256(b"\xa5" + struct.pack("<I", len(c)) + c).digest())
digest = hashlib.sha256(b"\x5a" + struct.pack("<I", len(chunks)) + b"".join(chunks)).digest()
ALG = 0x0103  # RSASSA-PKCS1-v1_5 with SHA2-256
signed = lp(lp(struct.pack("<I", ALG) + lp(digest))) + lp(lp(cert.public_bytes(serialization.Encoding.DER))) + lp(b"")
sig = key.sign(signed, padding.PKCS1v15(), hashes.SHA256())
pub = key.public_key().public_bytes(serialization.Encoding.DER, serialization.PublicFormat.SubjectPublicKeyInfo)
v2 = lp(lp(lp(signed) + lp(lp(struct.pack("<I", ALG) + lp(sig))) + lp(pub)))
pair = struct.pack("<QI", len(v2) + 4, 0x7109871A) + v2
size = len(pair) + 24
block = struct.pack("<Q", size) + pair + struct.pack("<Q", size) + b"APK Sig Block 42"
eocd = bytearray(d[e:])
struct.pack_into("<I", eocd, 16, cd + len(block))
open(dst, "wb").write(d[:cd] + block + d[cd:e] + bytes(eocd))
