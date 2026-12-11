package nikoservice

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"libcore/nikopb"

	"google.golang.org/grpc/codes"
)

// a WireGuard .conf of one peer; the keys are placeholders, not keys
func wireGuardConf(endpoint string) string {
	key := strings.Repeat("A", 43) + "="
	return "[Interface]\nAddress = 10.0.0.2/32\nPrivateKey = " + key + "\n\n[Peer]\nPublicKey = " + key +
		"\nAllowedIPs = 0.0.0.0/0\nEndpoint = " + endpoint + "\n"
}

func zipOf(t *testing.T, entries map[string]string, order ...string) []byte {
	t.Helper()
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	for _, name := range order {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(f, entries[name])
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func runFileImport(t *testing.T, client nikopb.NikoServiceClient, input *nikopb.ImportInput) *nikopb.TaskProgress {
	t.Helper()
	stream, err := client.Import(context.Background(), &nikopb.ImportRequest{Input: input})
	if err != nil {
		t.Fatal(err)
	}
	var last *nikopb.TaskProgress
	for {
		p, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		last = p
	}
	if last == nil || !last.Done {
		t.Fatalf("no result: %v", last)
	}
	return last
}

// A file is read as the app reads a file: a WireGuard .conf named by its file, a .zip of them entry by entry (a
// folder and an entry of no profiles adding nothing), a text file's links; a text is read for its links alone.
func TestImportFiles(t *testing.T) {
	client := serve(t, storeServer(t.TempDir()))
	ctx := context.Background()

	conf := &nikopb.ImportInput{File: []byte(wireGuardConf("192.0.2.10:51820")), FileName: "home.conf"}
	preview, err := client.Recognize(ctx, conf)
	if err != nil || preview.Kind != nikopb.ImportPreview_PROFILES || len(preview.Profiles) != 1 {
		t.Fatalf("a .conf: %v %v", preview, err)
	}
	if p := preview.Profiles[0]; p.Type != "wg" || p.Name != "home" || p.Address != "192.0.2.10:51820" {
		t.Fatalf("a .conf's profile: %v", p)
	}
	// the same text pasted is no link: nothing
	if preview, err = client.Recognize(ctx, &nikopb.ImportInput{Text: wireGuardConf("192.0.2.10:51820")}); err != nil ||
		preview.Kind != nikopb.ImportPreview_NOTHING {
		t.Fatalf("a pasted .conf: %v %v", preview, err)
	}

	archive := zipOf(t, map[string]string{
		"configs/":         "",
		"configs/nl.conf":  wireGuardConf("192.0.2.11:51820"),
		"configs/fi.conf":  wireGuardConf("192.0.2.12:51820"),
		"configs/read.txt": "no profiles here",
		"links.txt":        socksLink + "\n",
	}, "configs/", "configs/nl.conf", "configs/fi.conf", "configs/read.txt", "links.txt")
	zipped := &nikopb.ImportInput{File: archive, FileName: "WireGuard.ZIP"}
	if preview, err = client.Recognize(ctx, zipped); err != nil || len(preview.Profiles) != 3 {
		t.Fatalf("an archive: %v %v", preview, err)
	}
	var names []string
	for _, p := range preview.Profiles {
		names = append(names, p.Name)
	}
	if strings.Join(names, ",") != "nl,fi,SOCKS5" {
		t.Fatalf("the archive's profiles: %v", names)
	}
	result := runFileImport(t, client, zipped)
	if result.Code != 0 || len(result.Ids) != 3 {
		t.Fatalf("the archive's import: %v", result)
	}

	// what is no archive, and an archive of nothing
	if _, err = client.Recognize(ctx, &nikopb.ImportInput{File: []byte("PK no archive"), FileName: "a.zip"}); code(err) != codes.InvalidArgument {
		t.Fatalf("no archive: %v", err)
	}
	result = runFileImport(t, client, &nikopb.ImportInput{File: []byte("PK no archive"), FileName: "a.zip"})
	if result.Code != int32(codes.InvalidArgument) {
		t.Fatalf("no archive imported: %v", result)
	}
	// a Clash config whose proxies are no list: the file is refused, not the daemon failing
	if _, err = client.Recognize(ctx, &nikopb.ImportInput{File: []byte("proxies: 7\n"), FileName: "clash.yaml"}); code(err) != codes.InvalidArgument {
		t.Fatalf("a wrong Clash config: %v", err)
	}
	empty := zipOf(t, map[string]string{"read.txt": "nothing"}, "read.txt")
	if preview, err = client.Recognize(ctx, &nikopb.ImportInput{File: empty, FileName: "a.zip"}); err != nil ||
		preview.Kind != nikopb.ImportPreview_NOTHING {
		t.Fatalf("an archive of no profiles: %v %v", preview, err)
	}
}

// An archive is bounded: what it unpacks to, all entries together, and how many entries it has; its entries' sizes
// are not taken at their word.
func TestImportArchiveLimits(t *testing.T) {
	// a few KiB that unpack to over 16 MiB
	big := zipOf(t, map[string]string{"a.txt": strings.Repeat("A", 9<<20), "b.txt": strings.Repeat("B", 9<<20)}, "a.txt", "b.txt")
	if len(big) > maxInput {
		t.Fatalf("the test's archive is %d bytes", len(big))
	}
	if _, err := parseArchive(big); code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "16 MiB") {
		t.Fatalf("over 16 MiB unpacked: %v", err)
	}
	entries := map[string]string{}
	var order []string
	for i := 0; i <= maxEntries; i++ {
		name := strings.Repeat("x", 1+i%7) + "/" + string(rune('a'+i%26)) + strings.Repeat("y", i/26)
		entries[name] = ""
		order = append(order, name)
	}
	if _, err := parseArchive(zipOf(t, entries, order...)); code(err) != codes.InvalidArgument {
		t.Fatalf("over %d entries: %v", maxEntries, err)
	}
	delete(entries, order[maxEntries])
	if _, err := parseArchive(zipOf(t, entries, order[:maxEntries]...)); err != nil {
		t.Fatalf("%d entries: %v", maxEntries, err)
	}

	// an entry that says it is small and is not: archive/zip ends it at the size it says, the import with it
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	header := &zip.FileHeader{Name: "a.txt", Method: zip.Deflate}
	f, err := w.CreateHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(f, strings.Repeat("A", 17<<20))
	w.Close()
	data := out.Bytes()
	// the sizes the archive's directory and the entry's header give, set to 1
	if bytes.Count(data, le32(17<<20)) == 0 {
		t.Fatal("the archive names no size to lie about")
	}
	lied := bytes.ReplaceAll(data, le32(17<<20), le32(1))
	if _, err := parseArchive(lied); code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), zip.ErrFormat.Error()) {
		t.Fatalf("an entry larger than it says: %v", err)
	}
}

func le32(v uint32) []byte { return []byte{byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)} }
