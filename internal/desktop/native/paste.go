package native

import "termferry/internal/desktop/paste"

func (a *Native) GetPastePreferences() (paste.Preferences, error) {
	dir, err := DefaultDataDir()
	if err != nil {
		return paste.Preferences{}, err
	}
	return paste.ReadPreferences(dir), nil
}

func (a *Native) SetPastePreferences(p paste.Preferences) error {
	dir, err := DefaultDataDir()
	if err != nil {
		return err
	}
	return paste.SavePreferences(dir, p)
}
