The signed test vectors of arngory/niko-routes (`testdata/vectors/`, its `docs/FORMAT.md` §10), as of its commit

    c4feec2b80b2fc597bf36f904f1f6fabf47ec1d6

`basic/`: the public keys and `expected/`, the bytes a reader fetches. `refuse/`: files a reader must refuse,
each with its signature and, in its `README`, the reason. The keys are throwaway, TEST ONLY, of epoch 0, which no
build trusts; their secret halves are not copied.

Copied by `pull.sh`, never edited by hand. To take a newer vector:

    libcore/nikorules/testdata/vectors/pull.sh <commit>
