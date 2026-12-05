The signed test vectors of arngory/niko-routes (`testdata/vectors/`, its `docs/FORMAT.md` §10) are copied here by
`pull.sh`: the public keys and `expected/`, the bytes a reader fetches. The keys are throwaway, TEST ONLY, of epoch 0,
which no build trusts; their secret halves are not copied.

None is copied yet: the vector is being cut again for the format decisions of 2026-12-05 (a signature file per key
ID, the trusted comments with the tag's name, `epoch` in `timestamp.json`), and the one of commit
`55a1e98adbf185bba28b2e9f2ec3ddb143bcc12e` no longer verifies under them. When its commit is known:

    libcore/nikorules/testdata/vectors/pull.sh <commit>

which writes the files and this README with the commit it took; then take the skip out of `TestServerVector`
(`vector_test.go`). Nothing here is edited by hand.
