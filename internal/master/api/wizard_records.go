package api

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

var (
	wizardTag              = regexp.MustCompile(`^drool-[a-z0-9]{16}$`)
	errWizardRecordChanged = errors.New("同名或同任务的记录与提交内容不一致，请先核对已保存的配置")
)

// --- 名称用于阻止误用其他任务的记录，任务标签用于找回已经改名的记录 ---
func savedWizardPlan(tx *gorm.DB, want store.Plan) (store.Plan, error) {
	var rows []store.Plan
	err := tx.Where("name = ? OR node_tags_json = ?", want.Name, want.NodeTagsJSON).Limit(2).Find(&rows).Error
	if err != nil || len(rows) == 0 {
		return store.Plan{}, err
	}
	saved := rows[0]
	want.ID, want.CreatedAt, want.UpdatedAt = saved.ID, saved.CreatedAt, saved.UpdatedAt
	if len(rows) != 1 || want != saved {
		return store.Plan{}, errWizardRecordChanged
	}
	return saved, nil
}

func wizardPlanTags(raw string) bool {
	var tags []string
	return json.Unmarshal([]byte(raw), &tags) == nil && len(tags) == 1 && wizardTag.MatchString(tags[0])
}

// --- 模板名自带本次任务标识，旧模板被修改后不能替向导继续开户 ---
func wizardTemplateName(name string) bool {
	i := strings.LastIndex(name, " (")
	return i > 0 && strings.HasSuffix(name, ")") && wizardTag.MatchString(name[i+2:len(name)-1])
}

func savedWizardTemplate(db *gorm.DB, want store.SubTemplate) (store.SubTemplate, error) {
	var saved store.SubTemplate
	err := db.Where("name = ?", want.Name).Limit(1).Find(&saved).Error
	if err != nil || saved.ID == 0 {
		return store.SubTemplate{}, err
	}
	want.ID, want.CreatedAt, want.UpdatedAt = saved.ID, saved.CreatedAt, saved.UpdatedAt
	if want != saved {
		return store.SubTemplate{}, errWizardRecordChanged
	}
	return saved, nil
}

// --- 拉取之前在数据库中核对来源，重试只读取编号、匹配结果和原有节点数 ---
func savedWizardSource(db *gorm.DB, want store.ExternalSub) (uint, int, error) {
	var rows []struct {
		ID          uint
		Matches     bool
		ParsedCount *int
	}
	const fields = `id, (enabled AND name = ? AND tags_json = ? AND source_type = ? AND url_or_uri = ? AND user_agent = ?) AS matches, ` + externalParsedCount
	err := db.Model(&store.ExternalSub{}).Select(fields, want.Name, want.TagsJSON, want.SourceType, want.URLOrURI, want.UserAgent).
		Where("name = ? OR tags_json = ?", want.Name, want.TagsJSON).Limit(2).Find(&rows).Error
	if err != nil || len(rows) == 0 {
		return 0, 0, err
	}
	row := rows[0]
	if len(rows) != 1 || !row.Matches || row.ParsedCount == nil || *row.ParsedCount <= 0 {
		return 0, 0, errWizardRecordChanged
	}
	return row.ID, *row.ParsedCount, nil
}
