package core

// 新式表单（Discord 的 Label 组件，type 18）：表单里可以放下拉框，每一项有标题和说明。
// 我们用的 discordgo v0.29.0 还不认识 Label：
//   - 发：自己定义 ModalLabel、ModalText、ModalSelect，自己写 JSON；
//   - 收：带 Label 的表单提交，discordgo 解析会失败（unknown component type: 18），
//     交互结构里 Data 是 nil。所以另外挂一个原始事件处理：把提交里的每个 Label 换成
//     ActionsRow + TextInput（下拉选的值用换行连起来放进 value），再解析成普通的 InteractionCreate，
//     模块照旧用 ModalSubmitData() 读值。
//   见 bot.go：带 Label 的表单只走原始事件这条路，普通事件那条遇到 Data 为 nil 的表单提交直接跳过。

import (
	"encoding/json"
	"strings"

	"github.com/bwmarrin/discordgo"
)

const labelComponentType discordgo.ComponentType = 18

// ModalLabel 表单里带标题的一项，里面放一个 ModalText 或 ModalSelect。
type ModalLabel struct {
	Label       string
	Description string
	Component   discordgo.MessageComponent
}

func (ModalLabel) Type() discordgo.ComponentType { return labelComponentType }

func (l ModalLabel) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Type        discordgo.ComponentType    `json:"type"`
		Label       string                     `json:"label"`
		Description string                     `json:"description,omitempty"`
		Component   discordgo.MessageComponent `json:"component"`
	}{labelComponentType, l.Label, l.Description, l.Component})
}

// ModalText 放在 ModalLabel 里的输入框（不带自己的标题）。
type ModalText struct {
	CustomID    string
	Style       discordgo.TextInputStyle
	Value       string
	Placeholder string
	Required    bool
	MaxLength   int
}

func (ModalText) Type() discordgo.ComponentType { return discordgo.TextInputComponent }

func (t ModalText) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Type        discordgo.ComponentType  `json:"type"`
		CustomID    string                   `json:"custom_id"`
		Style       discordgo.TextInputStyle `json:"style"`
		Value       string                   `json:"value,omitempty"`
		Placeholder string                   `json:"placeholder,omitempty"`
		Required    bool                     `json:"required"`
		MaxLength   int                      `json:"max_length,omitempty"`
	}{discordgo.TextInputComponent, t.CustomID, t.Style, t.Value, t.Placeholder, t.Required, t.MaxLength})
}

// ModalSelect 放在 ModalLabel 里的下拉框（单选）。Required=false 时可以不选。
type ModalSelect struct {
	CustomID    string
	Placeholder string
	Options     []discordgo.SelectMenuOption
	Required    bool
}

func (ModalSelect) Type() discordgo.ComponentType { return discordgo.SelectMenuComponent }

func (s ModalSelect) MarshalJSON() ([]byte, error) {
	minV := 1
	if !s.Required {
		minV = 0
	}
	return json.Marshal(struct {
		Type        discordgo.ComponentType      `json:"type"`
		CustomID    string                       `json:"custom_id"`
		Placeholder string                       `json:"placeholder,omitempty"`
		Options     []discordgo.SelectMenuOption `json:"options"`
		Required    bool                         `json:"required"`
		MinValues   int                          `json:"min_values"`
		MaxValues   int                          `json:"max_values"`
	}{discordgo.SelectMenuComponent, s.CustomID, s.Placeholder, s.Options, s.Required, minV, 1})
}

// HasLabelModal 原始 INTERACTION_CREATE 是不是带 Label 的表单提交。
func HasLabelModal(raw []byte) bool {
	var v struct {
		Type discordgo.InteractionType `json:"type"`
		Data struct {
			Components []struct {
				Type discordgo.ComponentType `json:"type"`
			} `json:"components"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &v) != nil || v.Type != discordgo.InteractionModalSubmit {
		return false
	}
	for _, c := range v.Data.Components {
		if c.Type == labelComponentType {
			return true
		}
	}
	return false
}

// NormalizeLabelModal 把带 Label 的表单提交改写成 discordgo 认识的样子，再解析成 InteractionCreate。
// 每个 Label 变成一行 ActionsRow + TextInput：输入框照原值，下拉框的值用换行连起来。
// 不认识的组件（比如纯文字说明）去掉。
func NormalizeLabelModal(raw []byte) (*discordgo.InteractionCreate, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, err
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(top["data"], &data); err != nil {
		return nil, err
	}
	var comps []json.RawMessage
	if err := json.Unmarshal(data["components"], &comps); err != nil {
		return nil, err
	}
	type input struct {
		Type     discordgo.ComponentType `json:"type"`
		CustomID string                  `json:"custom_id"`
		Value    string                  `json:"value"`
		Values   []string                `json:"values"`
	}
	type row struct {
		Type       discordgo.ComponentType `json:"type"`
		Components []map[string]any        `json:"components"`
	}
	text := func(in input) map[string]any {
		v := in.Value
		if in.Type != discordgo.TextInputComponent {
			v = strings.Join(in.Values, "\n")
		}
		return map[string]any{"type": discordgo.TextInputComponent, "custom_id": in.CustomID, "value": v}
	}
	var out []row
	for _, c := range comps {
		var head struct {
			Type       discordgo.ComponentType `json:"type"`
			Component  input                   `json:"component"`
			Components []input                 `json:"components"`
		}
		if err := json.Unmarshal(c, &head); err != nil {
			return nil, err
		}
		switch head.Type {
		case labelComponentType:
			if head.Component.CustomID != "" {
				out = append(out, row{Type: discordgo.ActionsRowComponent, Components: []map[string]any{text(head.Component)}})
			}
		case discordgo.ActionsRowComponent:
			r := row{Type: discordgo.ActionsRowComponent}
			for _, in := range head.Components {
				if in.CustomID != "" {
					r.Components = append(r.Components, text(in))
				}
			}
			if len(r.Components) > 0 {
				out = append(out, r)
			}
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	data["components"] = b
	if top["data"], err = json.Marshal(data); err != nil {
		return nil, err
	}
	fixed, err := json.Marshal(top)
	if err != nil {
		return nil, err
	}
	var ic discordgo.InteractionCreate
	if err := json.Unmarshal(fixed, &ic); err != nil {
		return nil, err
	}
	return &ic, nil
}
