package kit

import "github.com/egoist/mygo/ui"

// MaxBitmapSide bounds either side of a bitmap decoded from what comes
// from outside: a page's screenshot, an image uploaded or fetched. A GPU
// renderer makes one texture of the bitmap, and Metal aborts the process
// past 16,384 pixels a side, which MyGo does not check: a long mail's
// page, screenshot under a frosted dialog, was 1,392 × 20,214 pixels
// (112 MB). Half the Metal limit keeps a margin, and the memory lower.
const MaxBitmapSide = 8192

// AvatarMaxSide bounds an avatar's or an account icon's pixels. The
// largest shows at 72 DIP (a contact's detail), 216 pixels at 3x, while a
// photo or favicon may be 1,024 pixels a side, 4 MB decoded, and the mail
// list keeps one per sender.
const AvatarMaxSide = 256

// DecodeBitmap decodes a PNG, JPEG or GIF to at most maxSide pixels a
// side, never more than MaxBitmapSide (maxSide 0 asks for that), keeping
// its proportions; a smaller picture keeps its size. It decodes scaled, so
// the picture's own pixels are never all held at once where the format
// allows (a PNG).
func DecodeBitmap(data []byte, maxSide int) (*ui.Bitmap, error) {
	if maxSide <= 0 || maxSide > MaxBitmapSide {
		maxSide = MaxBitmapSide
	}
	return ui.DecodeBitmapScaled(data, maxSide)
}
