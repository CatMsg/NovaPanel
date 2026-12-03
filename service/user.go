package service

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/CatMsg/NovaPanel/config"
	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/logger"
	"github.com/CatMsg/NovaPanel/security"
	"github.com/CatMsg/NovaPanel/util/common"
	"gorm.io/gorm"
)

const (
	maxAdminUsernameBytes       = 128
	maxAPITokenDescriptionBytes = 256
	minAdminPasswordRunes       = 15
)

type UserService struct {
}

type CredentialChangeStatus struct {
	Required bool   `json:"required"`
	UserID   uint   `json:"userId,omitempty"`
	Username string `json:"username,omitempty"`
}

var ErrInvalidCredentials = errors.New("invalid credentials")

const (
	authSessionEpochKey     = database.AuthSessionEpochSettingKey
	initialAuthSessionEpoch = database.InitialAuthSessionEpoch
	tokenExpirySecondsDay   = int64(24 * 60 * 60)
	maxUnixTimestamp        = int64(1<<63 - 1)
)

func (s *UserService) saveUserTx(tx *gorm.DB, user *model.User) error {
	if user == nil {
		return common.NewError("user can not be nil")
	}
	if user.Id > 0 {
		return tx.Save(user).Error
	}
	return tx.Model(model.User{}).Create(user).Error
}

func (s *UserService) resolveUserIDTx(tx *gorm.DB, username string) (uint, error) {
	user := &model.User{}
	err := tx.Model(model.User{}).Select("id").Where("username = ?", username).First(user).Error
	if err != nil {
		return 0, err
	}
	return user.Id, nil
}

func (s *UserService) GetFirstUser() (*model.User, error) {
	db := database.GetDB()

	user := &model.User{}
	err := db.Model(model.User{}).
		First(user).
		Error
	if err != nil {
		return nil, err
	}
	return user, nil
}

func (s *UserService) GetCredentialChangeStatus(username string) (CredentialChangeStatus, error) {
	if config.IsDevelopmentMode() || username == "" {
		return CredentialChangeStatus{}, nil
	}
	db := database.GetDB()
	if db == nil {
		return CredentialChangeStatus{}, errors.New("database is not initialized")
	}
	var user model.User
	if err := db.Model(model.User{}).Select("id", "username", "password").Where("username = ?", username).First(&user).Error; err != nil {
		return CredentialChangeStatus{}, err
	}
	if !security.IsDefaultUserPassword(user.Username, user.Password) {
		return CredentialChangeStatus{}, nil
	}
	return CredentialChangeStatus{Required: true, UserID: user.Id, Username: user.Username}, nil
}

func (s *UserService) UpdateFirstUser(username string, password string) error {
	if err := validateAdminUsername(username); err != nil {
		return err
	}
	if err := validateAdminPassword(password); err != nil {
		return err
	}
	hashedPassword, err := security.HashUserPassword(username, password)
	if err != nil {
		return err
	}
	return retryWriteTx(func(tx *gorm.DB) error {
		user := &model.User{}
		err := tx.Model(model.User{}).First(user).Error
		if database.IsNotFound(err) {
			user.Username = username
			user.Password = hashedPassword
			return s.saveUserTx(tx, user)
		} else if err != nil {
			return err
		}
		user.Username = username
		user.Password = hashedPassword
		if err := s.saveUserTx(tx, user); err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", user.Id).Delete(&model.Tokens{}).Error; err != nil {
			return err
		}
		return incrementAuthSessionEpochTx(tx)
	})
}

func (s *UserService) GetAuthSessionEpoch() (uint64, error) {
	return database.GetAuthSessionEpoch(database.GetDB())
}

func incrementAuthSessionEpochTx(tx *gorm.DB) error {
	if err := ensureDefaultSettingsTx(tx); err != nil {
		return err
	}
	return database.RotateAuthSessionEpoch(tx)
}

func (s *UserService) Login(username string, password string, remoteIP string) (string, error) {
	user, err := s.authenticate(username, password, remoteIP)
	if database.IsNotFound(err) {
		return "", ErrInvalidCredentials
	}
	if err != nil {
		return "", err
	}
	return user.Username, nil
}

func (s *UserService) LoginWithSessionEpoch(username, password, remoteIP string) (string, uint64, error) {
	user, err := s.authenticate(username, password, remoteIP)
	if database.IsNotFound(err) {
		return "", 0, ErrInvalidCredentials
	}
	if err != nil {
		return "", 0, err
	}

	epoch, err := s.authSessionEpochForCredential(user.Username, user.Password)
	if err != nil {
		return "", 0, err
	}
	return user.Username, epoch, nil
}

func (s *UserService) authenticate(username, password, remoteIP string) (*model.User, error) {
	user, err := s.checkUser(username, password, remoteIP)
	if database.IsNotFound(err) {
		return nil, ErrInvalidCredentials
	}
	return user, err
}

func (s *UserService) authSessionEpochForCredential(username, verifiedPasswordHash string) (uint64, error) {
	var epoch uint64
	err := database.GetDB().Transaction(func(tx *gorm.DB) error {
		var user model.User
		if err := tx.Select("password").Where("username = ?", username).First(&user).Error; err != nil {
			return err
		}
		if user.Password != verifiedPasswordHash {
			return ErrInvalidCredentials
		}
		current, err := database.GetAuthSessionEpoch(tx)
		epoch = current
		return err
	})
	return epoch, err
}

func (s *UserService) CheckUser(username string, password string, remoteIP string) *model.User {
	user, err := s.checkUser(username, password, remoteIP)
	if err != nil {
		if !database.IsNotFound(err) {
			logger.Warning("check user err:", err, " IP: ", remoteIP)
		}
		return nil
	}
	return user
}

func (s *UserService) checkUser(username string, password string, remoteIP string) (*model.User, error) {
	db := database.GetDB()

	user := &model.User{}
	err := db.Model(model.User{}).
		Where("username = ?", username).
		First(user).
		Error
	if err != nil {
		return nil, err
	}
	valid, needsUpgrade, err := security.VerifyPassword(user.Password, password)
	if err != nil {
		return nil, err
	}
	if !valid {
		return nil, gorm.ErrRecordNotFound
	}
	if needsUpgrade {
		hashedPassword, err := security.HashUserPassword(user.Username, password)
		if err != nil {
			return nil, err
		}
		err = retryWriteTx(func(tx *gorm.DB) error {
			result := tx.Model(model.User{}).
				Where("id = ? AND password = ?", user.Id, user.Password).
				Update("password", hashedPassword)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected == 0 {
				latest := &model.User{}
				if err := tx.Model(model.User{}).Where("id = ?", user.Id).First(latest).Error; err != nil {
					return err
				}
				stillValid, _, err := security.VerifyPassword(latest.Password, password)
				if err != nil {
					return err
				}
				if !stillValid {
					return gorm.ErrRecordNotFound
				}
				user.Password = latest.Password
			} else {
				user.Password = hashedPassword
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	lastLoginTxt := time.Now().Format("2006-01-02 15:04:05") + " " + remoteIP
	err = retryWrite(func(db *gorm.DB) error {
		return db.Model(model.User{}).
			Where("username = ?", username).
			Update("last_logins", &lastLoginTxt).Error
	})
	if err != nil {
		logger.Warning("unable to log login data", err)
	}
	return user, nil
}

func (s *UserService) GetUsers() (*[]model.User, error) {
	var users []model.User
	db := database.GetDB()
	err := db.Model(model.User{}).Select("id,username,last_logins").Scan(&users).Error
	if err != nil {
		return nil, err
	}
	return &users, nil
}

func (s *UserService) ChangePass(id string, oldPass string, newUser string, newPass string) error {
	if err := validateAdminUsername(newUser); err != nil {
		return err
	}
	if err := validateAdminPassword(newPass); err != nil {
		return err
	}
	return retryWriteTx(func(tx *gorm.DB) error {
		user := &model.User{}
		err := tx.Model(model.User{}).Where("id = ?", id).First(user).Error
		if err != nil {
			return err
		}
		valid, _, err := security.VerifyPassword(user.Password, oldPass)
		if err != nil {
			return err
		}
		if !valid {
			return gorm.ErrRecordNotFound
		}
		hashedPassword, err := security.HashUserPassword(newUser, newPass)
		if err != nil {
			return err
		}
		user.Username = newUser
		user.Password = hashedPassword
		if err := s.saveUserTx(tx, user); err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", user.Id).Delete(&model.Tokens{}).Error; err != nil {
			return err
		}
		return incrementAuthSessionEpochTx(tx)
	})
}

func validateAdminPassword(password string) error {
	if !utf8.ValidString(password) {
		return common.NewError("password must be valid UTF-8")
	}
	if utf8.RuneCountInString(password) < minAdminPasswordRunes {
		return common.NewErrorf("password must contain at least %d characters", minAdminPasswordRunes)
	}
	return nil
}

func validateAdminUsername(username string) error {
	if strings.TrimSpace(username) == "" {
		return common.NewError("username can not be empty")
	}
	if len(username) > maxAdminUsernameBytes {
		return common.NewErrorf("username cannot exceed %d bytes", maxAdminUsernameBytes)
	}
	for _, char := range username {
		if unicode.IsControl(char) {
			return common.NewError("username cannot contain control characters")
		}
	}
	return nil
}

func (s *UserService) LoadTokens() ([]byte, error) {
	tokens, _, err := s.LoadTokenSnapshot()
	return tokens, err
}

func (s *UserService) LoadTokenSnapshot() ([]byte, uint64, error) {
	db := database.GetDB()
	var tokenJSON []byte
	var epoch uint64
	err := db.Transaction(func(tx *gorm.DB) error {
		var err error
		epoch, err = database.GetAuthSessionEpoch(tx)
		if err != nil {
			return err
		}
		var tokens []model.Tokens
		if err := tx.Model(model.Tokens{}).Preload("User").Where("expiry == 0 or expiry > ?", time.Now().Unix()).Find(&tokens).Error; err != nil {
			return err
		}
		result := make([]map[string]interface{}, 0, len(tokens))
		for _, token := range tokens {
			if token.User == nil {
				continue
			}
			result = append(result, map[string]interface{}{
				"token":    token.Token,
				"expiry":   token.Expiry,
				"username": token.User.Username,
			})
		}
		tokenJSON, err = json.Marshal(result)
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	return tokenJSON, epoch, nil
}

func (s *UserService) GetUserTokens(username string) (*[]model.Tokens, error) {
	db := database.GetDB()
	var token []model.Tokens
	err := db.Model(model.Tokens{}).Select("id,desc,'****' as token,expiry,user_id").Where("user_id = (select id from users where username = ?)", username).Find(&token).Error
	if err != nil && !database.IsNotFound(err) {
		println(err.Error())
		return nil, err
	}
	return &token, nil
}

func (s *UserService) AddToken(username string, expiry int64, desc string) (string, error) {
	var err error
	if len(desc) > maxAPITokenDescriptionBytes {
		return "", common.NewErrorf("token description cannot exceed %d bytes", maxAPITokenDescriptionBytes)
	}
	if expiry > 0 {
		expiry, err = tokenExpiryFromDays(expiry, time.Now().Unix())
	} else if expiry < 0 {
		return "", common.NewError("token expiry days cannot be negative")
	}
	if err != nil {
		return "", err
	}
	secret := common.Random(32)
	token := &model.Tokens{
		Token:  security.HashAPIToken(secret),
		Desc:   desc,
		Expiry: expiry,
	}

	err = retryWrite(func(db *gorm.DB) error {
		userId, err := s.resolveUserIDTx(db, username)
		if err != nil {
			return err
		}
		token.UserId = userId
		return db.Create(token).Error
	})
	if err != nil {
		return "", err
	}

	return secret, nil
}

func (s *UserService) DeleteToken(id, username string) error {
	return retryWrite(func(db *gorm.DB) error {
		result := db.Model(model.Tokens{}).
			Where("id = ? AND user_id = (SELECT id FROM users WHERE username = ?)", id, username).
			Delete(&model.Tokens{})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}

func tokenExpiryFromDays(days, now int64) (int64, error) {
	if days < 0 {
		return 0, common.NewError("token expiry days cannot be negative")
	}
	if days == 0 {
		return 0, nil
	}
	if now < 0 || days > (maxUnixTimestamp-now)/tokenExpirySecondsDay {
		return 0, common.NewError("token expiry is too large")
	}
	return days*tokenExpirySecondsDay + now, nil
}
