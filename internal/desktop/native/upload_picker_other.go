//go:build !darwin

package native

// A null result asks the frontend to open its mixed file and folder browser.
func (a *Native) PickLocalUploadItems(title string) ([]LocalUploadItem, error) {
	return nil, nil
}
