package nikoservice

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"path"
	"strconv"
	"strings"

	"libcore/nikofmt"
	"libcore/nikopb"
	"libcore/nikosub"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// A file's import as the app's import of a file reads it (AddActivity.importFile): a .zip, WireGuard's archive, entry
// by entry, each read as RawUpdater.parseRaw reads a file with the entry's name; two differences, both on purpose:
// ".zip" in any case (the app's is lower case only), and a .conf's profile named by the entry's last element, "nl"
// for configs/nl.conf (the app's "configs/nl"); another file whole, the same way
// with its own name (nikosub.Parse: a Clash config, a WireGuard .conf, JSON, base64 of links, links). A text (a paste,
// the clipboard, a QR code) is read for its links alone (nikofmt.ParseText), as the app reads one.

const (
	// maxUnpacked is the most an archive unpacks to, all its entries together: the app's MAX_IMPORT_BYTES
	maxUnpacked = 16 << 20
	// maxEntries is the most entries an archive may have, files and folders
	maxEntries = 1000
)

// archiveSlots: two archives are unpacked at a time, whoever asks (Recognize is not one task per user as Import is),
// so what unpacking holds stays a few times maxUnpacked
var archiveSlots = make(chan struct{}, 2)

// zipInput: the input is an archive by its file's name, as the app takes one
func zipInput(input *nikopb.ImportInput) bool {
	return input != nil && input.Text == "" && strings.HasSuffix(strings.ToLower(input.FileName), ".zip")
}

// parseInput is what an input's import would add: text is inputText's ("" for an archive).
func parseInput(input *nikopb.ImportInput, text string) ([]nikofmt.Bean, error) {
	if input == nil || input.Text != "" || len(input.File) == 0 {
		return nikofmt.ParseText(text, nikofmt.DefaultSettings)
	}
	if zipInput(input) {
		return parseArchive(input.File)
	}
	return parseFile(text, path.Base(input.FileName))
}

// parseFile is a file's profiles as RawUpdater.parseRaw reads them; none for a file of none. A subscription's link
// goes through (*nikofmt.SubscriptionFound), what the file's reading refused is INVALID_ARGUMENT (a Clash config
// whose proxies are no list, say): the file is wrong, not the daemon.
func parseFile(text, name string) ([]nikofmt.Bean, error) {
	beans, err := nikosub.Parse(text, name, nikofmt.DefaultSettings)
	var found *nikofmt.SubscriptionFound
	switch {
	case errors.Is(err, nikosub.ErrNoProfiles):
		return nil, nil
	case err == nil, errors.As(err, &found):
		return beans, err
	}
	return nil, status.Error(codes.InvalidArgument, "the file "+strconv.Quote(name)+": "+err.Error())
}

// parseArchive reads each file of a .zip as a file of its name; a folder is skipped, an entry of no profiles adds
// none. INVALID_ARGUMENT for what is no archive, or unpacks to more than maxUnpacked, or has more than maxEntries.
func parseArchive(data []byte) ([]nikofmt.Bean, error) {
	archiveSlots <- struct{}{}
	defer func() { <-archiveSlots }()
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "the file is no .zip archive: "+err.Error())
	}
	if len(archive.File) > maxEntries {
		return nil, status.Error(codes.InvalidArgument, "the archive has over "+strconv.Itoa(maxEntries)+" entries")
	}
	tooLarge := status.Error(codes.InvalidArgument, "the archive unpacks to over "+strconv.Itoa(maxUnpacked>>20)+" MiB")
	left := int64(maxUnpacked)
	var beans []nikofmt.Bean
	for _, entry := range archive.File {
		if entry.FileInfo().IsDir() {
			continue
		}
		// archive/zip stops an entry at the size it says it has (ErrFormat past it), and that size is held against
		// what is left; the reading's own bound (readEntry) stays for a reader that would not
		if entry.UncompressedSize64 > uint64(left) {
			return nil, tooLarge
		}
		content, err := readEntry(entry, left)
		if err != nil {
			return nil, err
		}
		if int64(len(content)) > left {
			return nil, tooLarge
		}
		left -= int64(len(content))
		// the entry's name names its profiles (a WireGuard .conf's), never a path the daemon opens
		parsed, err := parseFile(nikofmt.DecodeUTF8(content), path.Base(entry.Name))
		if err != nil {
			return nil, err
		}
		beans = append(beans, parsed...)
		if len(beans) > maxImport {
			return nil, errOverImport
		}
	}
	return beans, nil
}

// readEntry is an entry's content, at most left+1 bytes of it.
func readEntry(entry *zip.File, left int64) ([]byte, error) {
	reader, err := entry.Open()
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "the archive's "+strconv.Quote(entry.Name)+": "+err.Error())
	}
	defer reader.Close()
	content, err := io.ReadAll(io.LimitReader(reader, left+1))
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "the archive's "+strconv.Quote(entry.Name)+": "+err.Error())
	}
	return content, nil
}
