package database

import (
	"strings"

	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/security"
	"gorm.io/gorm"
)

func migrateLegacyAPITokens(tx *gorm.DB) error {
	var tokens []model.Tokens
	if err := tx.Model(&model.Tokens{}).Select("id", "token").Order("id").Find(&tokens).Error; err != nil {
		return err
	}
	for _, token := range tokens {
		if strings.TrimSpace(token.Token) == "" || security.IsHashedAPIToken(token.Token) {
			continue
		}
		result := tx.Model(&model.Tokens{}).
			Where("id = ? AND token = ?", token.Id, token.Token).
			Update("token", security.HashAPIToken(token.Token))
		if result.Error != nil {
			return result.Error
		}
	}
	return nil
}
