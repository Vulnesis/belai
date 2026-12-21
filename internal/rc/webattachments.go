package rc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/vulnesis/belai/internal/factorylink"
	"github.com/vulnesis/belai/internal/sessionsync"
)

// Website attachments. A website prompt or start names its files and images
// by hash (sessionsync.AttachmentRef); the bytes stay on the website until the
// host fetches them here. What comes back is checked against the size and
// hash the reference gave, and is then an untrusted RemoteAttachment like a
// Keleustes one: AdmitAttachments admits it (imageguard for an image, the
// host's classifier for text) before a model sees a byte.

// FileGetter reads one website-held file by its SHA-256, at most max bytes
// and one more (sessionsync.Client.SessionFile).
type FileGetter interface {
	SessionFile(ctx context.Context, hostID, sha string, max int64) ([]byte, error)
}

// CheckAttachmentRefs says why a list of references is refused, or "": the
// count, each name, media type, size and hash, and the total. The bounds are
// factorylink's, so a website attachment and a Keleustes one have one rule.
func CheckAttachmentRefs(refs []sessionsync.AttachmentRef) string {
	if len(refs) > factorylink.MaxAttachments {
		return fmt.Sprintf("at most %d attachments", factorylink.MaxAttachments)
	}
	var total int64
	seen := map[string]bool{}
	for _, a := range refs {
		if a.Name == "" || len(a.Name) > 255 || strings.ContainsAny(a.Name, "/\\") || strings.ContainsFunc(a.Name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return "an attachment has no plain file name"
		}
		limit, ok := factorylink.AttachmentMediaTypes[a.MediaType]
		if !ok {
			return "only PNG and JPEG images and UTF-8 text files can be attached"
		}
		if a.Size <= 0 || a.Size > limit {
			return fmt.Sprintf("an attachment is larger than %d KiB", limit>>10)
		}
		if len(a.SHA256) != 64 || strings.Trim(a.SHA256, "0123456789abcdef") != "" {
			return "an attachment carries no SHA-256"
		}
		if seen[a.SHA256] {
			return "an attachment is listed twice"
		}
		seen[a.SHA256] = true
		total += a.Size
	}
	if total > factorylink.MaxAttachmentTotalBytes {
		return fmt.Sprintf("attachments total at most %d MiB", factorylink.MaxAttachmentTotalBytes>>20)
	}
	return ""
}

// FetchAttachmentRefs checks refs and reads each file from the website,
// refusing one whose bytes do not match the size and hash it was listed with.
// Nothing it returns is admitted yet.
func FetchAttachmentRefs(ctx context.Context, g FileGetter, hostID string, refs []sessionsync.AttachmentRef) ([]sessionsync.RemoteAttachment, error) {
	if why := CheckAttachmentRefs(refs); why != "" {
		return nil, errors.New(why)
	}
	if g == nil {
		return nil, errors.New("this host cannot fetch attachments")
	}
	out := make([]sessionsync.RemoteAttachment, 0, len(refs))
	for _, a := range refs {
		data, err := g.SessionFile(ctx, hostID, a.SHA256, a.Size)
		if err != nil {
			return nil, fmt.Errorf("%s could not be fetched", attachmentName(a.Name))
		}
		sum := sha256.Sum256(data)
		if int64(len(data)) != a.Size || hex.EncodeToString(sum[:]) != a.SHA256 {
			return nil, fmt.Errorf("%s does not match its size and SHA-256", attachmentName(a.Name))
		}
		out = append(out, sessionsync.RemoteAttachment{Name: a.Name, MediaType: a.MediaType, SHA256: a.SHA256, Data: data})
	}
	return out, nil
}

// attachmentName is a reference's name as a refusal may quote it.
func attachmentName(name string) string {
	if len(name) > 64 {
		name = name[:64]
	}
	return fmt.Sprintf("%q", name)
}
