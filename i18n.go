package main

import "strings"

// Category of a help request. Keys are stable (they go into logs and notifications).
type Category struct {
	Key   string
	Emoji string
}

var categories = []Category{
	{"problem", "🐞"},
	{"down", "🔥"},
	{"help", "🙋"},
	{"account", "🔑"},
	{"idea", "💡"},
	{"newservice", "✨"},
}

type texts map[string]string

var i18n = map[string]texts{
	"pt": {
		"lang":             "pt-BR",
		"other_lang":       "en",
		"other_label":      "English",
		"title":            "Pedir ajuda",
		"kicker":           "bolha.io · ajuda",
		"brand":            "ajuda",
		"source":           "código",
		"part_of":          "parte da",
		"h1":               "Precisa de <em>ajuda</em>?",
		"lede":             "Conta o que está acontecendo. O pedido chega na hora para quem cuida da bolha, por e-mail, Mattermost e Mastodon.",
		"what":             "O que está acontecendo?",
		"cat.problem":      "Encontrei um problema",
		"cat.problem.d":    "algo não funciona como deveria",
		"cat.down":         "Serviço fora do ar",
		"cat.down.d":       "um site ou app da bolha não abre",
		"cat.help":         "Preciso de ajuda",
		"cat.help.d":       "dúvida, acesso, qualquer coisa",
		"cat.account":      "Pedir conta ou convite",
		"cat.account.d":    "cadastro para aprovar, convite para entrar",
		"account.hint":     "Diga em qual serviço e, se já se cadastrou, com qual usuário. <strong>PeerTube e Pixelfed</strong>: aprovamos o cadastro que você fez lá. <strong>WriteFreely e BookWyrm</strong>: mandamos um convite para o seu e-mail.",
		"err.service":      "Diga em qual serviço você quer a conta.",
		"cat.idea":         "Sugerir melhoria",
		"cat.idea.d":       "algo que poderia ficar melhor",
		"cat.newservice":   "Sugerir novo serviço",
		"cat.newservice.d": "uma ferramenta que a bolha poderia ter",
		"service":          "Qual serviço?",
		"service.ph":       "ex.: bolha.us, pixelfed, mattermost",
		"message":          "Descreva",
		"message.ph":       "O que você tentou fazer, o que aconteceu, desde quando…",
		"you":              "Como falar com você",
		"name":             "Nome",
		"email":            "E-mail",
		"mastodon":         "Mastodon",
		"mastodon.ph":      "@voce@bolha.us",
		"whatsapp":         "WhatsApp",
		"whatsapp.ph":      "+55 11 91234-5678",
		"required":         "obrigatório",
		"optional":         "opcional",
		"send":             "Enviar pedido",
		"privacy":          "Seus dados só são usados para responder a este pedido.",
		"ok.h1":            "Pedido <em>enviado</em>",
		"ok.lede":          "Já avisamos quem cuida da bolha. A resposta vai para o seu e-mail.",
		"ok.id":            "Número do pedido",
		"ok.again":         "Fazer outro pedido",
		"fail.h1":          "Não deu para <em>enviar</em>",
		"fail.lede":        "Nenhum dos canais de aviso respondeu agora. Tente de novo em alguns minutos ou chame @gutocarvalho@bolha.us no Mastodon.",
		"err.name":         "Diga seu nome.",
		"err.email":        "Informe um e-mail válido.",
		"err.cat":          "Escolha o que está acontecendo.",
		"err.message":      "Descreva o problema (até 4000 caracteres).",
		"err.mastodon":     "Use o formato @usuario@instancia.",
		"err.whatsapp":     "Use só números, com DDI e DDD.",
		"err.toofast":      "Opa, rápido demais. Confira os dados e envie de novo.",
		"err.expired":      "O formulário expirou. Confira os dados e envie de novo.",
		"err.rate":         "Muitos pedidos seguidos. Espere um pouco e tente de novo.",
		"status":           "status dos serviços",
		"services":         "todos os serviços",
		"notes":            "novidades",
		"notes.h1":         "Novidades",
		"notes.lede":       "O que mudou em cada versão do formulário de ajuda.",
	},
	"en": {
		"lang":             "en",
		"other_lang":       "pt",
		"other_label":      "Português",
		"title":            "Get help",
		"kicker":           "bolha.io · help",
		"brand":            "help",
		"source":           "source code",
		"part_of":          "part of",
		"h1":               "Need <em>help</em>?",
		"lede":             "Tell us what is going on. Your request reaches the people who run bolha right away, by e-mail, Mattermost and Mastodon.",
		"what":             "What is going on?",
		"cat.problem":      "I found a problem",
		"cat.problem.d":    "something doesn't work as it should",
		"cat.down":         "Service is down",
		"cat.down.d":       "a bolha site or app won't load",
		"cat.help":         "I need help",
		"cat.help.d":       "a question, access, anything",
		"cat.account":      "Request an account or invite",
		"cat.account.d":    "sign-up to approve, invite to join",
		"account.hint":     "Tell us which service and, if you already signed up, your username. <strong>PeerTube and Pixelfed</strong>: we approve the sign-up you made there. <strong>WriteFreely and BookWyrm</strong>: we send an invite to your e-mail.",
		"err.service":      "Tell us which service you want an account on.",
		"cat.idea":         "Suggest an improvement",
		"cat.idea.d":       "something that could be better",
		"cat.newservice":   "Suggest a new service",
		"cat.newservice.d": "a tool bolha could offer",
		"service":          "Which service?",
		"service.ph":       "e.g. bolha.us, pixelfed, mattermost",
		"message":          "Describe it",
		"message.ph":       "What you tried to do, what happened, since when…",
		"you":              "How to reach you",
		"name":             "Name",
		"email":            "E-mail",
		"mastodon":         "Mastodon",
		"mastodon.ph":      "@you@bolha.us",
		"whatsapp":         "WhatsApp",
		"whatsapp.ph":      "+1 555 123 4567",
		"required":         "required",
		"optional":         "optional",
		"send":             "Send request",
		"privacy":          "Your details are only used to answer this request.",
		"ok.h1":            "Request <em>sent</em>",
		"ok.lede":          "The people who run bolha have been notified. The answer will go to your e-mail.",
		"ok.id":            "Request number",
		"ok.again":         "Send another request",
		"fail.h1":          "Couldn't <em>send</em> it",
		"fail.lede":        "None of the notification channels answered right now. Try again in a few minutes or reach @gutocarvalho@bolha.us on Mastodon.",
		"err.name":         "Tell us your name.",
		"err.email":        "Enter a valid e-mail.",
		"err.cat":          "Choose what is going on.",
		"err.message":      "Describe the problem (up to 4000 characters).",
		"err.mastodon":     "Use the format @user@instance.",
		"err.whatsapp":     "Digits only, with country and area code.",
		"err.toofast":      "Whoa, too fast. Check your details and send again.",
		"err.expired":      "The form expired. Check your details and send again.",
		"err.rate":         "Too many requests in a row. Wait a bit and try again.",
		"status":           "service status",
		"services":         "all services",
		"notes":            "release notes",
		"notes.h1":         "Release notes",
		"notes.lede":       "What changed in each version of the help form.",
	},
}

// pickLang: ?lang= wins, then the host (help.* is English), then pt.
func pickLang(host, query string, enHosts []string) string {
	if query == "pt" || query == "en" {
		return query
	}
	h := strings.ToLower(strings.Split(host, ":")[0])
	for _, e := range enHosts {
		if h == e {
			return "en"
		}
	}
	return "pt"
}
