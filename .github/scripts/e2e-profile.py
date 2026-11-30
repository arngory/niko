"""The ID of the first profile of a type in a copy of the app's database (Room's proxy_entities), or of the newest
with a third argument "last"; nothing while there is none or the copy was taken mid-write. Arguments: the database
file, the type (ProxyEntity.TYPE_*), optionally "last" (ci.yml, e2e).

With "form-a" as the third argument, of the VLESS profiles (the type given) the one of XHTTP form A, told by its mode
stream-one in its bean (Kryo writes an ASCII string with the high bit of its last byte set: "stream-on" is in the
bytes as it is): its ID, its order and the highest order of the REALITY rows of its group (Vision's flow in the bean,
no stream-one), "-" without one."""
import sqlite3
import sys

if sys.argv[3:4] == ["form-a"]:
    try:
        db = sqlite3.connect(sys.argv[1])
        rows = db.execute("SELECT id, groupId, userOrder, vmessBean FROM proxy_entities WHERE type = ?",
                          (int(sys.argv[2]),)).fetchall()
    except sqlite3.Error:
        rows = []
    form_a = [r for r in rows if r[3] and b"stream-on" in r[3]]
    if form_a:
        fid, group, order, _ = form_a[0]
        reality = [r[2] for r in rows if r[1] == group and r[3] and b"xtls-rprx-visio" in r[3] and b"stream-on" not in r[3]]
        print(fid, order, max(reality) if reality else "-")
    sys.exit(0)

try:
    db = sqlite3.connect(sys.argv[1])
    order = "DESC" if sys.argv[3:4] == ["last"] else "ASC"
    row = db.execute("SELECT id FROM proxy_entities WHERE type = ? ORDER BY id %s LIMIT 1" % order, (int(sys.argv[2]),)).fetchone()
except sqlite3.Error:
    row = None
if row:
    print(row[0])
