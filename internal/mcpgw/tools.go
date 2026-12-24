package mcpgw

type tool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Schema      object `json:"inputSchema"`
	Annotations object `json:"annotations"`
	scope       string
}

func catalogEntry(name, description, scope string, props object, required ...string) tool {
	schema := object{"type": "object", "additionalProperties": false, "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	annotations := object{"readOnlyHint": true}
	if scope == propose {
		annotations = object{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": false, "openWorldHint": false}
	}
	return tool{name, description, schema, annotations, scope}
}

var catalog = []tool{
	catalogEntry("ajq_list_workspaces", "利用できる作業場所を一覧します。", read, object{}),
	catalogEntry("ajq_create_job", "承認が必要なジョブを提案します。", propose, object{
		"workspace": object{"type": "string"}, "title": object{"type": "string", "maxLength": 200}, "prompt": object{"type": "string"},
		"agent": object{"type": "string"}, "client_request_id": object{"type": "string"},
		"permission":         object{"type": "string", "enum": []string{"read_only", "workspace_write"}, "default": "read_only"},
		"tier":               object{"type": "string", "enum": []string{"light", "standard", "deep"}},
		"expected_artifacts": object{"type": "array", "items": object{"type": "string"}},
	}, "workspace", "title", "prompt"),
	catalogEntry("ajq_get_job", "自分のジョブの状態と公開済みの写しを取得します。", read, object{"job_id": object{"type": "string", "format": "uuid"}}, "job_id"),
	catalogEntry("ajq_list_jobs", "自分のジョブを新しい順に一覧します。", read, object{"state": object{"type": "string"}, "limit": object{"type": "integer", "minimum": 1, "maximum": 20, "default": 10}}),
}
