package providers

import "encoding/json"

// Catálogo das fontes: dados estáticos, sem ambiente nem rede.
const (
	Datadog     = "datadog"
	CloudWatch  = "cloudwatch"
	AppDynamics = "appdynamics"
	Generic     = "generic"
)

var IDs = []string{Datadog, CloudWatch, AppDynamics, Generic}

func Known(id string) bool {
	for _, k := range IDs {
		if k == id {
			return true
		}
	}
	return false
}

// SourceOf diz qual fonte enviou o evento do webhook único: o campo `source` do corpo; sem ele, o envelope
// do SNS (o CloudWatch não deixa personalizar o corpo); sem nenhum dos dois, o formato genérico.
// Valor desconhecido: "".
func SourceOf(body []byte) string {
	var record map[string]json.RawMessage
	_ = json.Unmarshal(body, &record)
	raw, has := record["source"]
	if !has {
		var typ, topic string
		if json.Unmarshal(record["Type"], &typ) == nil && json.Unmarshal(record["TopicArn"], &topic) == nil && record["Type"] != nil && record["TopicArn"] != nil {
			return CloudWatch
		}
		return Generic
	}
	var s string
	if json.Unmarshal(raw, &s) == nil && Known(s) {
		return s
	}
	return ""
}
