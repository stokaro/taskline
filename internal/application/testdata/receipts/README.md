# Stored receipt results of earlier builds

Each `schemaN/<command type>.json` file holds the `result` column of one
`command_receipts` row, byte for byte, as an earlier build wrote it. A
receipt replays its result for as long as the store keeps the receipt, so
every later build must decode these bytes to the same task. The files have
no final newline because the stored values have none; `.gitattributes`
keeps Git from changing them.

| Directory | Build | Schema | What it pins |
| --- | --- | --- | --- |
| `schema2/` | 3ee7037 (P1-01b2) | 2 | results without `activation_seq`, `archived_at` or `deleted_at`, and the status spelled `cancelled` |
| `schema3/` | 467bd9a (P1-02a1) | 3 | one result per task command type of that build |
| `schema5/` | b99448d (P1-02a2, part 1) | 5 | a pinned task as `tasks.create` stores it, and a `tasks.update` result, both without `deadline` or `overdue_at` |

The schema 2 build has no command that cancels a task, so it stores a
canceled task only when another writer left one in the store.
`schema2/tasks.cancel.json` is the output of that build's receipt encoder
(`encodeTask`, which every receipt result of the build goes through) for
such a task. Every other file comes from a command the build ran against a
real store.

`TestStoredResultsOfEarlierBuilds` in `internal/application` decodes every
file by its command type through `CheckReceipt` and checks the task it
holds; `TestAResultOfSchema2Replays` in `internal/storage/sqlite` replays
one through a real store.

## Regenerating

The generators are in `gen/`, as `.go.txt` files so that this build does
not compile them. Never regenerate a directory with a later build: the
point of the files is what the earlier build wrote.

```sh
git archive --format=tar -o /tmp/s2.tar 3ee7037
git archive --format=tar -o /tmp/s3.tar 467bd9a
mkdir /tmp/s2 /tmp/s3
tar -xf /tmp/s2.tar -C /tmp/s2
tar -xf /tmp/s3.tar -C /tmp/s3

data=$PWD/internal/application/testdata/receipts
cp $data/gen/schema2_receipts_test.go.txt /tmp/s2/internal/storage/sqlite/zz_receipts_gen_test.go
cp $data/gen/schema2_cancel_test.go.txt /tmp/s2/internal/application/zz_receipts_gen_test.go
cp $data/gen/schema3_receipts_test.go.txt /tmp/s3/internal/storage/sqlite/zz_receipts_gen_test.go
git archive --format=tar -o /tmp/s5.tar b99448d
mkdir /tmp/s5
tar -xf /tmp/s5.tar -C /tmp/s5
cp $data/gen/schema5_receipts_test.go.txt /tmp/s5/internal/storage/sqlite/zz_receipts_gen_test.go

rm -f $data/schema2/*.json $data/schema3/*.json $data/schema5/*.json
(cd /tmp/s2 && RECEIPTS_OUT=$data/schema2 go test -count=1 -tags receiptsgen \
    -run 'TestGenerateReceipts|TestGenerateCancelResult' ./internal/storage/sqlite ./internal/application)
(cd /tmp/s3 && RECEIPTS_OUT=$data/schema3 go test -count=1 -tags receiptsgen \
    -run TestGenerateReceipts ./internal/storage/sqlite)
(cd /tmp/s5 && RECEIPTS_OUT=$data/schema5 go test -count=1 -tags receiptsgen \
    -run TestGenerateReceipts ./internal/storage/sqlite)
```

The generators use a fixed clock and a seeded ID sequence, so a run
reproduces the committed files exactly; `git diff` after a run must be
empty.
