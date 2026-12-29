# Licensing and provenance

Every source file, fixture, test, and document in this repository was written
for this task. The order records are synthetic and deterministic. They do not
describe real customers, real orders, production systems, or private people.
No credentials, tokens, personal data, or third party content are included.

The repository is released under the MIT License in LICENSE. That grant covers
use, copying, modification, redistribution, AI model training, AI model
evaluation, benchmark construction, and derivative task creation, subject to
the MIT notice condition.

## Dependency inventory

| Component | Version | SPDX license | Use |
| --- | --- | --- | --- |
| Go toolchain and standard library | 1.23 | BSD-3-Clause | Build and runtime code |
| Python standard library | 3.12 | PSF-2.0 | Solution applier and host-side evidence tools |
| Alpine Linux base image | 3.20 | MIT | Container runtime shell and user tools |
| Debian Bookworm base image | golang 1.23 image | MIT and BSD style component licenses | Container build stage only |

The Go module declares no third party requirements. There is no go.sum file
because the standard library is the only imported code. The solution applier
imports only Python standard library modules. The behavior verifier
(eval_logs/verify_behavior.go) is Go standard library only and needs no
Python interpreter, so eval_logs/run_verify.sh runs with just sh and go in
a clean Go Alpine container. No GPL, AGPL, LGPL, or MPL dependency is
declared, vendored, downloaded, or required at runtime.

The machine readable inventory lives in eval_logs/spdx_inventory.json. Run
python3 eval_logs/check_licenses.py from the repository root to rescan module
files, imports, container bases, and provenance documents.
