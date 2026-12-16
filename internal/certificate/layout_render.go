package certificate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
)

func (s *service) renderLayoutPDF(ctx context.Context, layout Layout, data PreviewData, verifyURL string, assets AssetReader) ([]byte, error) {
	if s.render == nil {
		return nil, rendererUnavailable(nil)
	}
	prepared := layout
	var backgroundPDF []byte
	var box PDFPage
	if layout.BackgroundMediaID != nil {
		if assets == nil {
			return nil, notSetUp(CodeAssetStorageUnavailable)
		}
		asset, err := assets.ReadAsset(ctx, *layout.BackgroundMediaID)
		if err != nil {
			return nil, err
		}
		if isPDF(asset.ContentType) {
			if err := checkBackgroundPDF(asset.Data); err != nil {
				return nil, err
			}
			backgroundPDF = asset.Data
			placed := false
			if layout.BackgroundPlacement != nil {
				if backgroundPDF, placed, err = s.placedBackground(ctx, layout, asset.Data, assets); err != nil {
					return nil, err
				}
			}
			if placed {
				// A placed copy is a page of the layout's size.
				box = PDFPage{WidthPt: layout.Width / pxPerPt, HeightPt: layout.Height / pxPerPt}
			} else if box, err = s.backgroundPDFBox(ctx, backgroundPDF); err != nil {
				return nil, err
			}
			prepared.BackgroundMediaID = nil
			prepared.BackgroundPlacement = nil
			prepared.BackgroundColor = "transparent"
		}
	}
	html, err := LayoutHTML(ctx, prepared, data, verifyURL, assets)
	if err != nil {
		return nil, err
	}
	if len(backgroundPDF) == 0 {
		return s.render.PDF(ctx, html)
	}
	renderer, ok := s.render.(PDFBackgroundRenderer)
	if !ok {
		return nil, rendererUnavailable(nil)
	}
	return renderer.PDFWithBackground(ctx, html, backgroundPDF, box)
}

// backgroundPDFBox is the page of a PDF background printed without a
// placement (LegacyPDFPlacement) as pdf-tools reads it: the renderer scales
// it to the page by its size. It is a one-page PDF that is not encrypted.
func (s *service) backgroundPDFBox(ctx context.Context, pdf []byte) (PDFPage, error) {
	info, err := s.pdfInfo(ctx, pdf)
	if err != nil {
		return PDFPage{}, err
	}
	switch {
	case info.Encrypted:
		return PDFPage{}, invalid(CodeBackgroundPDFEncrypted)
	case info.Pages != 1:
		return PDFPage{}, invalid(CodeBackgroundPDFPages)
	}
	return PDFPage{WidthPt: info.WidthPt, HeightPt: info.HeightPt}, nil
}

// placedBackground is the PDF background of a layout with a placement as
// it is laid under the page, and whether it is placed (a page of the
// layout's size): a published version's placed copy, read with its assets
// (issuance never calls pdf-tools for it); for a draft, placed now by
// pdf-tools (placePDF, cached). A version published before placed copies
// prints its PDF as it was published: as before, by the renderer's scale
// (LegacyPDFPlacement), its placement not applied; that PDF is not placed.
func (s *service) placedBackground(ctx context.Context, layout Layout, pdf []byte, assets AssetReader) ([]byte, bool, error) {
	if versions, ok := assets.(placedAssetReader); ok {
		placed, found, err := versions.ReadPlaced(ctx, *layout.BackgroundMediaID)
		switch {
		case errors.Is(err, errNotAVersion):
		case err != nil:
			return nil, false, err
		case !found:
			return pdf, false, nil
		default:
			sum := sha256.Sum256(placed.Data)
			if hex.EncodeToString(sum[:]) != placed.checksum {
				return nil, false, fmt.Errorf("certificate: the placed copy of %s does not match its checksum", layout.BackgroundMediaID)
			}
			return placed.Data, true, nil
		}
	}
	placed, err := s.placePDF(ctx, layout, pdf)
	return placed, err == nil, err
}
