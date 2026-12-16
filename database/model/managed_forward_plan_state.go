package model

type ManagedForwardPlanState struct {
	Id        uint   `json:"id" gorm:"primaryKey;autoIncrement:false"`
	HostId    string `json:"-" gorm:"size:64;not null"`
	PlanJSON  []byte `json:"-" gorm:"not null"`
	UpdatedAt int64  `json:"-" gorm:"not null"`
}
