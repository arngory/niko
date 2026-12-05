The signed test vectors of arngory/niko-routes (`testdata/vectors/`, its `docs/FORMAT.md` §10), as of its commit

    0236efe83ced2375952c8f36b836da3a1102d3ab

`basic/`: the public keys and `expected/`, the bytes a reader fetches. `refuse/`: files a reader must refuse,
each with its signature and, in its `README`, the reason. The keys are throwaway, TEST ONLY, of epoch 0, which no
build trusts; their secret halves are not copied.

Copied by `pull.sh`, never edited by hand. To take a newer vector:

    libcore/nikorules/testdata/vectors/pull.sh <commit>
