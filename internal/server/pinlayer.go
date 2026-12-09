package server

// Слой пинов: static/pinlayer.js вставляется в каждый HTML из /c/ (кроме ?preview=1) прямо
// текстом. Отдельным файлом он потребовал бы сетевого запроса из документа прототипа и не
// гарантировал бы, что выполнится раньше кода бандла.

import "bytes"

// pinLayerVersion — версия протокола слоя: маркер тега.
const pinLayerVersion = "2"

// pinLayerRev — ревизия текста слоя, параметр pl в адресе iframe. Растёт, когда слой научился
// новому без смены протокола: иначе HTML из суточного кеша браузера остался бы со старым слоем.
const pinLayerRev = "2.1"

var pinLayerSnippet = mustPinLayerSnippet()

func mustPinLayerSnippet() []byte {
	js, err := staticFS.ReadFile("static/pinlayer.js")
	if err != nil {
		panic(err)
	}
	if !inlineSafe(js) {
		panic("static/pinlayer.js: текст закрывает собственный тег <script>")
	}
	out := []byte(`<script data-proto-pins="` + pinLayerVersion + `">`)
	out = append(out, js...)
	return append(out, "</script>"...)
}

func inlineSafe(js []byte) bool {
	return !bytes.Contains(bytes.ToLower(js), []byte("</script")) && !bytes.Contains(js, []byte("<!--"))
}
