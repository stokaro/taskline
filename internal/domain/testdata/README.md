# Domain test data

## zoneinfo.zip

The zones the domain tests resolve deadlines in, copied unchanged from the
`lib/time/zoneinfo.zip` of Go 1.27.4 (tzdata 2026c). That is the data the
binary falls back to (`time/tzdata`) on a host without a tz database, and it
is the slim form, so the offsets after a zone's last listed transition come
from its rule. Tests that pin instants load zones from this file, so a tzdata
update on the machine that runs them cannot change their answer.

To add a zone or move to a newer toolchain, rebuild the file from the
toolchain's copy with the zones of `pinnedZoneNames` in `zones_test.go`,
stored without compression and with a fixed timestamp:

```sh
python3 -I - "$(go env GOROOT)/lib/time/zoneinfo.zip" internal/domain/testdata/zoneinfo.zip \
	UTC Europe/Prague America/New_York ... <<'PY'
import sys, zipfile
src, dst, names = sys.argv[1], sys.argv[2], sorted(sys.argv[3:])
z = zipfile.ZipFile(src)
with zipfile.ZipFile(dst, "w", zipfile.ZIP_STORED) as out:
    for n in names:
        out.writestr(zipfile.ZipInfo(n, date_time=(1980, 1, 1, 0, 0, 0)), z.read(n))
PY
```

Then update the version in this file. A newer tzdata can change the
expected instants of the fixed cases; check each change against the tzdata
NEWS before you accept it.
