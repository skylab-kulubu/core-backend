package media

// CheckForPurpose runs on data the checks and the re-encoding an upload for
// purposeName would (its size, its type by content, its decoding), and
// stores nothing: a one-time import's dry run (docs/instagram-import.md)
// finds an image core would refuse before anything is written. The purpose
// is the reviewed catalogue's, as the server's.
func CheckForPurpose(purposeName string, data []byte) error {
	purpose, ok := reviewedCatalogue().Lookup(purposeName)
	if !ok || purposeName == PurposeLegacy {
		return &PurposeRefusal{Err: ErrPurposeUnknown, Purpose: purposeName}
	}
	if len(data) == 0 {
		return ErrInvalid
	}
	_, err := purposeFile(purpose, data)
	return err
}
