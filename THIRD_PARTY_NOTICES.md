# Third-Party Notices

## Sing-Box

NovaPanel includes `github.com/sagernet/sing-box v1.15.0-beta.6`, official
commit `ad93cbc1c4088f025dcc57842f66e76cb8c29085`, with narrowly scoped,
hash-pinned local integration patches. They add optional MASQUE identity,
address and peer-route policy hooks and rule-set diagnostic metadata.
The official archive, exact patches, regression test, checksums,
provenance, license, and verification instructions are included in
`third_party/sing-box` and `docs/SING_BOX_BETA6_INTEGRATION.md`.

Copyright (C) 2022 by nekohasekai. Sing-Box is licensed under GPL-3.0-or-later,
without warranty. Its license additionally prohibits using the application's
name or implying association in derivative works without prior consent.
The original notice is included in `licenses/sing-box-LICENSE`; the full GPL v3
text is provided in the accompanying `LICENSE` file.

## Mieru

NovaPanel Linux release packages include the `mita` server from
[enfein/mieru](https://github.com/enfein/mieru), version `3.34.1`, built from
commit `8b42e23979d14d5afe078d21f9e7d4a6407389b2` with NovaPanel's authenticated
local bridge patch in `patches/mieru-novapanel-bridge-auth.patch` and session
user/IP reporting patch in `patches/mieru-novapanel-source-ip.patch`.

Mieru is licensed under the GNU General Public License v3.0. Its source code and
license are available from the upstream repository. The release build fetches
the pinned source commit, applies both published patches, runs the relevant
SOCKS5, protocol, and CLI tests, and builds the binary reproducibly.

## MaxMind DB reader

NovaPanel uses github.com/oschwald/maxminddb-golang/v2 v2.9.1. Optional DB-IP Lite data is downloaded separately. See docs/SUBSCRIPTION_ACCESS.md.

ISC License

Copyright (c) 2015, Gregory J. Oschwald <oschwald@gmail.com>

Permission to use, copy, modify, and/or distribute this software for any
purpose with or without fee is hereby granted, provided that the above
copyright notice and this permission notice appear in all copies.

THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES WITH
REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF MERCHANTABILITY
AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR ANY SPECIAL, DIRECT,
INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES WHATSOEVER RESULTING FROM
LOSS OF USE, DATA OR PROFITS, WHETHER IN AN ACTION OF CONTRACT, NEGLIGENCE OR
OTHER TORTIOUS ACTION, ARISING OUT OF OR IN CONNECTION WITH THE USE OR
PERFORMANCE OF THIS SOFTWARE.
