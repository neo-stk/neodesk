package api

import "github.com/neodeskapp/neodesk/neodesk-server/db"

// codeLog keeps the times of an account's wrong two-factor codes in the
// database, for auth.WrongCodes.
type codeLog struct{ db db.Database }

func (l codeLog) WrongCodeTimes(userID int64) (string, int64, error) {
	kept, err := l.db.GetConfig(db.WrongCodesKey(userID))
	if err != nil {
		return "", 0, err
	}
	user, err := l.db.GetUserByID(userID)
	if err != nil || user == nil {
		return kept, 0, err
	}
	return kept, user.CredentialsChangedAt, nil
}

func (l codeLog) SwapWrongCodeTimes(userID int64, old, next string) (bool, error) {
	key := db.WrongCodesKey(userID)
	if old == "" {
		if added, err := l.db.AddConfig(key, next); err != nil || added {
			return added, err
		}
	}
	return l.db.CompareAndSwapConfig(key, old, next)
}
