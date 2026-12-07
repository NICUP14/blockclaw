package telegram

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"blockclaw/internal/chat"
)

// maxFileName is the longest name, in bytes, a received file is saved
// under. Common filesystems stop at 255.
const maxFileName = 200

// incoming is a file in a message, with the name to use when Telegram
// gives none (photos and voice notes never have one).
type incoming struct {
	attachment
	fallback string
}

// attachmentsOf lists the files a message carries.
func attachmentsOf(m *message) []incoming {
	var found []incoming
	add := func(file *attachment, fallback string) {
		if file != nil {
			found = append(found, incoming{*file, fallback})
		}
	}
	// Telegram announces an animation a second time as a document, for
	// clients that predate animations. It is one file.
	if m.Animation != nil {
		add(m.Animation, "animation.mp4")
	} else {
		add(m.Document, "file")
	}
	if len(m.Photo) > 0 {
		add(largestPhoto(m.Photo), "photo.jpg")
	}
	add(m.Audio, "audio.mp3")
	add(m.Video, "video.mp4")
	add(m.Voice, "voice.ogg")
	return found
}

// largestPhoto picks the full-size version of a photo; the others are
// thumbnails of it.
func largestPhoto(sizes []attachment) *attachment {
	best := &sizes[0]
	for i := range sizes {
		if sizes[i].Width*sizes[i].Height > best.Width*best.Height {
			best = &sizes[i]
		}
	}
	return best
}

// receiveFiles saves the files of a message to the inbox. A file Telegram
// will not hand over is reported with TooLarge set. The only error returned
// is ctx ending.
//
// A file that fails to arrive for another reason is logged and reported
// with an empty Path: the owner did send it, and the kernel should be able
// to say that it did not get through.
func (a *Adapter) receiveFiles(ctx context.Context, m *message) ([]chat.File, error) {
	var files []chat.File
	folder := "" // made when the first file is about to be saved
	for _, item := range attachmentsOf(m) {
		file := chat.File{Name: safeFileName(item.FileName, item.fallback), Size: item.FileSize}
		err := a.receive(ctx, item, &file, &folder, time.Unix(m.Date, 0))
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.Is(err, errOverLimit):
			file.TooLarge = true
		case err != nil:
			a.log.Error("telegram: could not fetch a received file",
				"message_id", m.MessageID, "size", item.FileSize, "error", err)
		}
		files = append(files, file)
	}
	if folder != "" {
		// Removing succeeds only when nothing was saved into the folder.
		os.Remove(folder)
	}
	return files, nil
}

// receive downloads one file into the message's inbox folder and fills in
// where it was saved. It returns errOverLimit for a file beyond what the
// Bot API lets a bot download.
func (a *Adapter) receive(ctx context.Context, item incoming, file *chat.File, folder *string, received time.Time) error {
	if item.FileSize > maxReceiveFile {
		return errOverLimit
	}
	var remote remoteFile
	if err := a.call(ctx, "getFile", params{"file_id": item.FileID}, &remote); err != nil {
		// The announced size can be missing; Telegram then refuses here.
		if refusedBecause(err, "too big") {
			return errOverLimit
		}
		return err
	}
	if remote.FilePath == "" {
		return errors.New("telegram getFile: the answer names no file path")
	}

	if *folder == "" {
		created, err := a.newInboxFolder(received)
		if err != nil {
			return err
		}
		*folder = created
	}
	path := filepath.Join(*folder, file.Name)
	size, err := a.saveFile(ctx, remote.FilePath, path)
	if err != nil {
		return err
	}
	file.Path, file.Size = path, size
	return nil
}

// newInboxFolder makes a fresh folder for the files of one message, so
// that two files with the same name never overwrite each other. The name
// starts with the time of the message, which keeps the inbox in order.
func (a *Adapter) newInboxFolder(received time.Time) (string, error) {
	if err := os.MkdirAll(a.inboxDir, 0o755); err != nil {
		return "", err
	}
	return os.MkdirTemp(a.inboxDir, received.Format("20060102-150405")+"-*")
}

// saveFile downloads a file to path and returns its size. Nothing is left
// behind when the download fails.
func (a *Adapter) saveFile(ctx context.Context, remotePath, path string) (int64, error) {
	out, err := os.Create(path)
	if err != nil {
		return 0, err
	}
	size, err := a.download(ctx, remotePath, out, maxReceiveFile)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(path)
		return 0, err
	}
	return size, nil
}

// safeFileName turns the name a sender gave a file into one that is safe to
// create inside the inbox: the base name only, nothing hidden, no control
// characters, not too long. The name comes from outside and is not trusted
// to be a name at all; "../../etc/passwd" becomes "passwd".
func safeFileName(name, fallback string) string {
	name = strings.ReplaceAll(name, `\`, "/")
	name = name[strings.LastIndex(name, "/")+1:]
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(strings.TrimLeft(name, ". "))
	if name == "" {
		return fallback
	}
	return shortenFileName(name)
}

// shortenFileName cuts a name down to maxFileName bytes, keeping its
// extension, which is what tells tools how to open the file.
func shortenFileName(name string) string {
	if len(name) <= maxFileName {
		return name
	}
	extension := filepath.Ext(name)
	if len(extension) > 16 {
		extension = ""
	}
	stem := name[:len(name)-len(extension)]
	for len(stem) > maxFileName-len(extension) {
		_, size := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-size]
	}
	return stem + extension
}
