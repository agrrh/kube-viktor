# kube-viktor Go Rewrite Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Переписать Kubernetes-контроллер kube-viktor с Python на Go, сохранив все внешние контракты (env `APP_*`, аннотации Pod'ов, действия, наблюдаемое поведение) 1:1.

**Architecture:** Пакеты-компоненты зеркалят Python-модули (`config`, `podmetricsanalyzer`, `podevictor`, `podselector`, `controller`), сборка — в `cmd/kube-viktor/main.go`. Подбор Pod'ов — client-go SharedIndexInformer; Prometheus — `net/http`; логи — `log/slog`; graceful shutdown — `signal.NotifyContext`.

**Tech Stack:** Go 1.22, k8s.io/client-go|api|apimachinery v0.31.3, github.com/stretchr/testify v1.10.0 (только тесты), стандартная библиотека.

**Spec:** `docs/superpowers/specs/2026-12-13-go-rewrite-design.md` (согласован 2026-12-13; читать вместе с планом, он — источник контрактных деталей).

## Global Constraints

- Модуль `github.com/agrrh/kube-viktor`; в go.mod версия go 1.22.x (тулчейн go1.22.2).
- Зависимости строго: `k8s.io/client-go`, `k8s.io/api`, `k8s.io/apimachinery` @ v0.31.3; `github.com/stretchr/testify` @ v1.10.0 (test-only). Всё остальное — стандартная библиотека.
- Имена/дефолты/разбор env — точно по таблице в секции «Внешние контракты» спеки. Ключевые тонкости: `APP_RUN_ONCE` — truthy-множество `{"1","yes","true","on"}` регистронезависимо; `APP_LOG_VERBOSE`/`APP_LOG_DEBUG` — **любая непустая строка** (включая `"0"`); `APP_LOOP_DELAY` — целое ≥ 0; `APP_LABELS_SELECTOR` — JSON-объект, значения любого типа; `APP_TRUSTED_QUERY_OVERRIDES` — JSON-массив, разбирается как `[]any` с поэлементной валидацией.
- Аннотации — точные ключи: `kube-viktor.agrrh.com/handle-action`, `kube-viktor.agrrh.com/metric-query`, `kube-viktor.agrrh.com/metric-threshold`.
- slog-уровни: default Warn; `APP_LOG_VERBOSE` → Info; `APP_LOG_DEBUG` → Debug (Debug приоритетнее). Python-CRITICAL-сообщения (`Initializing loop`, `Starting loop`, `Requested single run, stopping`) → уровень Error, текст без изменений.
- Ключевые фразы логов сохранить по смыслу и уровню (перечень — в секции «Внешние контракты» спеки и в задачах ниже).
- Обработка Pod'ов последовательная; HTTP-запросов к Prometheus без таймаута; без leader election; без CRD; без поддержки >1 реплики.
- Git: автор коммитов не менять (существующий конфиг), коммит в конце каждой задачи; перед коммитом — `gofmt -l .` пусто, `go vet ./...` чисто, `go test ./...` зелёный.

## Review Focus

Классы входов/отказов, которые спека подразумевает, но которые не ловятся happy-path; каждый привязан к именованному тесту в своей задаче:

1. Массив `value` в ответе Prometheus неверной формы (например `[1655497979.83]` без строки) → error-лог + «Pod не выбран», без паники → `TestValueWrongShape` (Task 2).
2. Pod с nil-картами Labels/Annotations/Limits (реальный API отдаёт nil) → трактуется как пустая карта, без паники → `TestNilAnnotationsPod` (Task 2), `TestOnlyFullySuitablePods` (кейс `no-labels`, Task 4), `TestDefaultActionWithoutAnnotations` (Task 3).
3. Ошибки API eviction/delete (PDB Conflict 409, Not Found 404) → error-лог, без паники, цикл продолжается → `TestAPIErrorsLoggedNotRaised` (Task 3).
4. Отрицательный `APP_LOOP_DELAY` → фатальный выход на старте, никогда не tight-loop → кейс `"-5"` в `TestLoadErrors` (Task 1).
5. `run_once` при нуле подходящих Pod'ов → ровно одна итерация, `Run` возвращается, логируется «Requested single run, stopping» → `TestRunOnceWithNoPods` (Task 5).

## File Structure

| Файл | Ответственность |
|---|---|
| `go.mod`, `go.sum` | модуль и зависимости по Global Constraints |
| `internal/config/config.go` (+`_test.go`) | env → структура `Config`, вся валидация на старте |
| `internal/podmetricsanalyzer/analyzer.go` (+`_test.go`) | форматирование запроса, HTTP к Prometheus, аннотации, trusted-паттерны |
| `internal/podevictor/evictor.go` (+`_test.go`) | выбор действия, log/evict/delete через узкие интерфейсы |
| `internal/podselector/selector.go` (+`_test.go`) | informer по Pod'ам, сериализация селектора, фильтр suitable |
| `internal/controller/controller.go` (+`_test.go`) | тело итерации, цикл, таймер, run_once |
| `internal/kubeconf/kubeconf.go` (+`_test.go`) | kubeconfig-файл → fallback in-cluster |
| `cmd/kube-viktor/main.go` | тонкая сборка: config, slog, signal ctx, компоненты |
| `Dockerfile` | multi-stage: golang:1.22-alpine → alpine:3.20 + ca-certificates |

Удаляется в Task 7: `kube-viktor/`, `tests/`, `pytest.ini`, `requirements.txt`, `requirements-dev.txt`.

---

### Task 1: Каркас модуля и internal/config

**Files:**
- Create: `go.mod`, `go.sum`
- Create: `internal/config/config.go`, `internal/config/config_test.go`

**Interfaces:**
- Consumes: —
- Produces (используется Tasks 5–6):
  ```go
  package config

  type Config struct {
      RunOnce               bool
      LoopDelaySeconds      int
      KubeconfigFile        string
      LabelsSelector        map[string]any
      HandleAction          string
      PromAddress           string
      PromQuery             string
      PromQueryThreshold    float64
      TrustedQueryOverrides []any
      LogLevel              slog.Level
  }

  func Load() (*Config, error)  // читает os.Getenv; ошибки — фатальные для приложения
  ```

- [ ] **Step 1: Инициализировать модуль и зависимости**

```bash
go mod init github.com/agrrh/kube-viktor
go get k8s.io/client-go@v0.31.3 k8s.io/api@v0.31.3 k8s.io/apimachinery@v0.31.3
go get github.com/stretchr/testify@v1.10.0
```

Ожидание: go.mod создан (версия go 1.22.x), зависимости разрешены.

- [ ] **Step 2: Написать падающие тесты `internal/config/config_test.go`**

Все тесты используют `t.Setenv` (очистка окружения на каждый кейс — автоматически). Имена и утверждения:

- `TestLoadDefaults` — при пустом окружении: `RunOnce=false`, `LoopDelaySeconds=15`, `KubeconfigFile=""`, `LabelsSelector` пустая не-nil карта, `HandleAction="log"`, `PromAddress="http://prometheus.metrics.svc:9090/api/v1/query"`, `PromQuery=""`, `PromQueryThreshold=0.8`, `TrustedQueryOverrides` пустой не-nil срез, `LogLevel=slog.LevelWarn`.
- `TestLoadRunOnceTruthy` — таблица: `"yes"`, `"YES"`, `"1"`, `"true"`, `"True"`, `"on"` → `RunOnce=true`; `"no"`, `"false"`, `"0"`, `""`, `"mayber"` → `false`.
- `TestLoadLogLevel` — `{}` → `slog.LevelWarn`; `APP_LOG_VERBOSE="1"` → `Info`; `APP_LOG_DEBUG="1"` → `Debug`; оба → `Debug`; `APP_LOG_VERBOSE="0"` (непустая строка!) → `Info`.
- `TestLoadErrors` — таблица невалидных значений, каждая даёт `error != nil`: `APP_LOOP_DELAY="abc"`, `APP_LOOP_DELAY="-5"` (Review Focus #4), `APP_PROM_QUERY_THRESHOLD="abc"`, `APP_LABELS_SELECTOR="{bad"`, `APP_LABELS_SELECTOR="[1,2]"` (валидный JSON, не объект), `APP_TRUSTED_QUERY_OVERRIDES="notjson"`.
- `TestLoadLenientValues` — `APP_LABELS_SELECTOR='{"app":1}'` → `LabelsSelector["app"]` присутствует (значение `float64(1)` из json); `APP_TRUSTED_QUERY_OVERRIDES='["a/b",42]'` → длина 2, второй элемент — не строка (`float64(42)`), но `Load` **без** ошибки.
- `TestLoadPassThrough` — валидные нестандартные значения доходят как есть: `APP_HANDLE_ACTION="evict"`, `APP_PROM_ADDRESS="http://prom.test:9090/api/v1/query"`, `APP_PROM_QUERY='sum(usage{{pod="{name}"}})'`, `APP_KUBECONFIG_FILE="/home/user/.kube/config"`, `APP_LOOP_DELAY="7"` → `LoopDelaySeconds=7`.

- [ ] **Step 3: Убедиться, что тесты падают**

Run: `go test ./internal/config/ -v`
Ожидание: FAIL — пакет не компилируется (нет `config.go`).

- [ ] **Step 4: Реализовать `internal/config/config.go`**

Ровно сигнатуры из блока Interfaces. Правила разбора (из спеки):
- truthy RUN_ONCE: `strings.ToLower(v) ∈ {"1","yes","true","on"}`.
- log level: `APP_LOG_DEBUG != ""` → Debug; else `APP_LOG_VERBOSE != ""` → Info; else Warn.
- `LOOP_DELAY`: `strconv.Atoi`; ошибка или `< 0` → error.
- `PROM_QUERY_THRESHOLD`: `strconv.ParseFloat(v, 64)`.
- `LABELS_SELECTOR`: `json.Unmarshal` в `map[string]any`; ошибка или не-объект → error; результат всегда не-nil.
- `TRUSTED_QUERY_OVERRIDES`: `json.Unmarshal` в `[]any` (НЕ `[]string`!); ошибка → error; результат не-nil.
- Все остальные поля — `os.Getenv` с дефолтами из таблицы спеки.

- [ ] **Step 5: Прогнать тесты и проверки**

Run: `go test ./internal/config/ -v && gofmt -l . && go vet ./...`
Ожидание: PASS; gofmt пустой; vet чистый. При необходимости `go mod tidy`.

- [ ] **Step 6: Коммит**

```bash
git add go.mod go.sum internal/config
git commit -m "feat: add Go module scaffold and config package"
```

---

### Task 2: internal/podmetricsanalyzer

**Files:**
- Create: `internal/podmetricsanalyzer/analyzer.go`, `internal/podmetricsanalyzer/analyzer_test.go`

**Interfaces:**
- Consumes: `corev1.Pod` (k8s.io/api/core/v1).
- Produces (используется Tasks 5–6):
  ```go
  package podmetricsanalyzer

  const (
      AnnotationQueryKey     = "kube-viktor.agrrh.com/metric-query"
      AnnotationThresholdKey = "kube-viktor.agrrh.com/metric-threshold"
  )

  func New(address, query string, threshold float64, trustedOverrides []any, log *slog.Logger) *Analyzer
  func (a *Analyzer) SelectForEviction(ctx context.Context, pod *corev1.Pod) bool
  ```
  `query == ""` → встроенный дефолт. `SelectForEviction` возвращает `true` только если Pod выбран для действия (Python возвращал pod/False/None — bool и есть порт).

- [ ] **Step 1: Написать падающие тесты `analyzer_test.go`**

Хелперы в том же пакете: `makePod(name, ns string, annotations map[string]string) *corev1.Pod` (Running, labels `{"app":"x"}`, memory limit 100Mi, как в Python `helpers.make_pod`); `promServer` — `httptest.Server`, возвращающий заданный JSON-тело и записывающий все пришедшие `query`-параметры (для утверждений «запроса не было» и «заформатированный запрос такой-то`); логгер — `slog.NewTextHandler(&buf, ...)` с буфером для проверок фраз.

Тесты (порт `tests/test_pod_metrics_analyzer.py` + Review Focus):
- Форматирование: `TestDefaultQueryFormatted` (дефолтный запрос подставил `{namespace}`/`{name}`; сравнить после нормализации пробелов с ожидаемой строкой из спеки); `TestCustomQueryFormatted` (`'custom_metric{{pod="{name}",ns="{namespace}"}}'` → `'custom_metric{pod="payload-1",ns="prod"}'`); `TestBrokenQueryMakesNoRequest` (`"broken{unclosed"` → `false` и сервер получил **0** запросов).
- Порог: `TestThresholdComparison` — таблица `"0.9"`→true, `"0.8"`→false (строгое `>`), `"0.3"`→false при threshold 0.8; `TestMultipleMetrics` — `("0.9","0.2")`→true (первая превысившая), `("0.3","0.4")`→false.
- Битые ответы: `TestPromErrorStatus` (`{"status":"error"}`→false); `TestConnectionError` (адрес закрытого порта→false); `TestUnparsableBody` (не-JSON→false); `TestEmptyResult` (`result: []`→false); `TestNoDataSection` (`{"status":"success"}` без data→false); `TestInfSkipped` (`"+inf"`→false, в логе «skipping»); `TestNaNValue` (`"NaN"`→false); `TestNonNumericValue` (`"not-a-number"`→false); `TestMissingValueField` (метрика без `value`→false); `TestValueWrongShape` (`"value":[1655497979.83]` — длина ≠ 2 → false, без паники; Review Focus #1); `TestHTTPStatusIgnored` (сервер отвечает 400 с телом `{"status":"error"}` → false, без error-лога в буфере — статус игнорируется, как requests).
- Аннотация запроса: `TestQueryAnnotationUntrustedIgnored` (есть аннотация, Pod не trusted → в сервер ушёл базовый запрос, warning в логе); `TestQueryAnnotationTrustedUsed` (trusted `["prod/pod-.*"]`, Pod `prod/pod-1` → в сервер ушёл отформатированный аннотационный запрос); `TestTrustedFullMatchOnly` (паттерн `prod/pod-1`, Pod `prod/pod-10` → игнор); `TestTrustedNoCrossNamespace` (паттерн `prod/pod-1`, Pod `staging/pod-1` → игнор); `TestMalformedTrustedSkipped` (паттерны `["no-slash", 42, "[unclosed/"]` → все пропущены с error-логами, Pod не trusted).
- Аннотация порога: `TestThresholdAnnotationMakesSelectable` (аннотация `0.5`, метрика `0.6`, дефолт 0.8 → true); `TestThresholdAnnotationMakesSafe` (аннотация `0.95`, метрика `0.9`, дефолт 0.8 → false); `TestInvalidThresholdAnnotationFallsBack` (аннотация `not-a-float`, дефолт 0.3, метрика `0.5` → true, error-лог).
- Nil-безопасность: `TestNilAnnotationsPod` (аннотации nil → сравнение с дефолтным порогом работает; Review Focus #2).
- Логи: `TestCheckingMetricsLog` (info-фраза «Checking metrics for Pod prod/pod-1» присутствует).

- [ ] **Step 2: Убедиться, что тесты падают**

Run: `go test ./internal/podmetricsanalyzer/ -v`
Ожидание: FAIL — пакет не компилируется.

- [ ] **Step 3: Реализовать `analyzer.go`**

- Константы аннотаций и дефолтный запрос — дословно из спеки (включая `{{ }}`-экранирование и пробелы):
  ```go
  const defaultQuery = `
        sum(
            container_memory_usage_bytes{{namespace="{namespace}",pod="{name}",container!="POD"}}
            /
            container_spec_memory_limit_bytes
        ) by (namespace, pod)
  `
  ```
- `New`: парсит trusted-паттерны — для каждого элемента `[]any`: не-строка → error-лог «... is not in namespace/pod form, skipping» + пропуск; нет `/` → то же; делится по **первому** `/`; каждая часть компилируется как `regexp` в обёртке `\A(?:...)\z` (семантика Python fullmatch); ошибка компиляции → error-лог «... is not a valid regex, skipping: ...» + пропуск.
- unexported `formatQuery(tmpl, name, namespace string) (string, error)`: ручной скан — `{{`→`{`, `}}`→`}`, точные `{name}`/`{namespace}`→подстановка, любая иная `{`→ошибка (вызывается **до** HTTP-запроса).
- `SelectForEviction(ctx, pod)`: info-лог «Checking metrics for Pod ns/name»; выбор запроса (аннотация только для trusted, иначе warning + базовый); `formatQuery` при ошибке → error-лог + `false` (без запроса); `http.NewRequestWithContext` GET с `url.Values{"query": ...}`; ошибка транспорта/декодирования → error-лог + `false`; **HTTP-статус не проверять**; `status != "success"` → `false`; перебор `data.result`: кастомный тип ответа, где `value` — массив `[float, string]` (неверная длина/тип → error-лог + `false`); `+Inf` (`math.IsInf`) → info-лог «... has +Inf value, skipping» + `false`; порог: аннотация `metric-threshold` парсится один раз на Pod (невалидная → error-лог + дефолт); `value > threshold` → warning-лог «ns/name: value > threshold» + `true`; иначе debug-лог; цикл по всем метрикам.
- Ответ Prometheus — свой тип с `json`-тегами: `{"status": string, "data": {"resultType": string, "result": []struct{ Metric map[string]string; Value []json.RawMessage }}` — длина `Value` ≠ 2 → ошибка.

- [ ] **Step 4: Прогнать тесты**

Run: `go test ./internal/podmetricsanalyzer/ -v && gofmt -l . && go vet ./...`
Ожидание: PASS.

- [ ] **Step 5: Коммит**

```bash
git add internal/podmetricsanalyzer
git commit -m "feat: port pod metrics analyzer to Go"
```

---

### Task 3: internal/podevictor

**Files:**
- Create: `internal/podevictor/evictor.go`, `internal/podevictor/evictor_test.go`

**Interfaces:**
- Consumes: `corev1.Pod`, `policyv1.Eviction`, `k8s.io/client-go/kubernetes` (только для `NewFromClientset`).
- Produces (используется Tasks 5–6):
  ```go
  package podevictor

  const AnnotationActionKey = "kube-viktor.agrrh.com/handle-action"

  type EvictionCreator interface { CreateEviction(ctx context.Context, namespace, name string) error }
  type PodDeleter interface { DeletePod(ctx context.Context, namespace, name string) error }

  func New(defaultAction string, evictions EvictionCreator, pods PodDeleter, log *slog.Logger) (*Evictor, error)
  func NewFromClientset(cs kubernetes.Interface, defaultAction string, log *slog.Logger) (*Evictor, error)
  func (e *Evictor) Handle(ctx context.Context, pod *corev1.Pod)  // ошибки API логируются внутри, не возвращаются
  ```
  `New` валидирует `defaultAction ∈ {"log","evict","delete"}`, иначе error, в сообщении которого есть само значение и все три действия (порт `TypeError` из Python).

- [ ] **Step 1: Написать падающие тесты `evictor_test.go`**

Fakes в тесте (порт `helpers.FakeKubeApi`): `recordingEvictions`/`recordingDeletions` — пишут вызовы в срез; `failingEvictions`/`failingDeletions` — возвращают заданную ошибку (например `errors.New("Evictions.policy/v1 \"payload-abc\" is forbidden: Conflict")`). Логгер — буферный `slog`.

Тесты (порт `tests/test_pod_evictor.py`):
- `TestDefaultActionWithoutAnnotations` — аннотации nil, default `evict` → запись в evictions, deletions пуста (Review Focus #2).
- `TestInvalidDefaultActionRejected` — `New("explode", ...)` → error, в сообщении есть `explode`, `log`, `evict`, `delete`.
- `TestLogActionTouchesNothing` — default `log` → ни одного вызова API; в логе «Performing LOG action» и «prod/payload-abc».
- `TestEvictActionCreatesEviction` — default `evict` → вызов CreateEviction с ns=`prod`, name=`payload-abc`.
- `TestDeleteActionDeletesPod` — default `log` + аннотация `delete` → вызов DeletePod с теми же ns/name.
- `TestAnnotationOverridesDefault` — default `log` + аннотация `evict` → eviction.
- `TestUnknownAnnotationFallsBackToDefault` — default `evict` + аннотация `explode` → eviction + error-лог; таблица включает пробельное значение `" evict"` (строгое сравнение, trim не делать).
- `TestEmptyAnnotationFallsBackToDefault` — default `delete` + аннотация `""` → deletion.
- `TestAPIErrorsLoggedNotRaised` — evictions/deletions возвращают 409-«Conflict» и 404-«Not Found» → `Handle` не паникует, в логе есть эти слова (Review Focus #3).
- `TestValidDefaultActionsAccepted` — таблица `log`/`evict`/`delete` → `New` без ошибки.

- [ ] **Step 2: Убедиться, что тесты падают**

Run: `go test ./internal/podevictor/ -v`
Ожидание: FAIL — пакет не компилируется.

- [ ] **Step 3: Реализовать `evictor.go`**

- `selectAction(pod)`: аннотация `AnnotationActionKey`; отсутствует/пустая → default; валидная → info-лог «Annotation overrides handle action, "default" becomes "override"»; невалидная → error-лог «Not overriding handle action, value unknown: "..."» + default.
- `Handle`: warn-лог `Performing LOG action: ns/name` / `... EVICT ...` / `... DELETE ...`; `evict` → `evictions.CreateEviction(ctx, ns, name)`, ошибка → error-лог; `delete` → `pods.DeletePod(ctx, ns, name)`, ошибка → error-лог.
- `NewFromClientset`: адаптер на `kubernetes.Interface` — `CreateEviction` создаёт `&policyv1.Eviction{TypeMeta: metav1.TypeMeta{Kind: "Eviction", APIVersion: "policy/v1"}, ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}}` через `cs.PolicyV1().Evictions(ns).Create` (TypeMeta выставить явно; fake-трекер его не требует, но API-серверу нужно), `DeletePod` — `cs.CoreV1().Pods(ns).Delete(ctx, name, metav1.DeleteOptions{})` (без явных опций — дефолтный grace period, как в Python).

- [ ] **Step 4: Прогнать тесты**

Run: `go test ./internal/podevictor/ -v && gofmt -l . && go vet ./...`
Ожидание: PASS.

- [ ] **Step 5: Коммит**

```bash
git add internal/podevictor
git commit -m "feat: port pod evictor to Go"
```

---

### Task 4: internal/podselector

**Files:**
- Create: `internal/podselector/selector.go`, `internal/podselector/selector_test.go`

**Interfaces:**
- Consumes: `kubernetes.Interface`, `corev1.Pod`, client-go `cache`/`client`.
- Produces (используется Tasks 5–6):
  ```go
  package podselector

  func New(cs kubernetes.Interface, labels map[string]any, log *slog.Logger) *Selector
  func (s *Selector) Start(ctx context.Context)                      // неблокирующий запуск informer'а
  func (s *Selector) WaitReady(timeout time.Duration)                // ждёт sync до timeout; по истечении proceeds в любом случае
  func (s *Selector) SuitablePods() []*corev1.Pod                    // отфильтрованные, отсортированы по (namespace, name)
  ```
  unexported: `serializeLabelSelector(labels map[string]any) string` — ключи **сортированы**, значения через `fmt.Sprint`, пары `k=v` через `,`; пустая карта → `""`.

- [ ] **Step 1: Написать падающие тесты `selector_test.go`**

Инфраструктура: `fake.NewClientset(pods...)`; селектор в тестах — `map[string]any{"app": "x"}` (или конкретный); асинхронность informer'а — `require.Eventually(t, cond, 5*time.Second, 50*time.Millisecond)`.

Тесты (порт `tests/test_pod_selector.py` с поправкой на informer):
- `TestSerializeLabelSelector` — `{"kube-viktor.agrrh.com/enabled":"true","tier":"db"}` → `"kube-viktor.agrrh.com/enabled=true,tier=db"`; пустая карта → `""`; `{"app":1}` → `"app=1"`.
- `TestOnlyFullySuitablePods` — fake c Pod'ами: `ok` (Running, labels, memory limit); `no-labels` (labels nil — Review Focus #2); `succeeded` (фаза Succeeded); `no-limits` (без memory limits); `cpu-only` (limits только cpu); `no-containers` (пустой spec.containers) → `SuitablePods()` содержит только `ok`.
- `TestMemoryLimitsOnAnyContainer` — sidecar без limits + main с `64Mi` → suitable.
- `TestDeletedPodForgotten` — создать Pod → Eventually виден → `cs.CoreV1().Pods(ns).Delete(...)` → Eventually исчез.
- `TestModifiedPodReevaluated` — создать Running-Pod → Eventually виден → обновить фазу на Succeeded (`cs.CoreV1().Pods(ns).Update`) → Eventually исчез (порт MODIFIED-события).
- `TestWaitReadyReturnsAfterSync` — с Pod'ами в fake: `WaitReady(2*time.Second)` возвращается быстро (< 1s); с пустым fake: тоже возвращается (отклонение №1 спеки: ноль Pod'ов — Go не ждёт полный timeout).
- `TestSuitablePodsSorted` — Pod'ы в двух namespace с обратным алфавитным порядком создания → результат отсортирован по (namespace, name).

Не портируется (осознанно): сценарии ручного watch-цикла — «watch failed → resubscribe in 5s» и синтетические события вроде BOOKMARK (Python-тесты подсовывали их в свой обработчик) — это внутренность reflector'а client-go (relist при 410, backoff, обработка типов событий), снаружи не видна; в Go-варианте своего кода для них нет.

- [ ] **Step 2: Убедиться, что тесты падают**

Run: `go test ./internal/podselector/ -v`
Ожидание: FAIL — пакет не компилируется.

- [ ] **Step 3: Реализовать `selector.go`**

- `New`: `serializeLabelSelector`; `cache.NewFilteredListWatchFromClient(cs.CoreV1().RESTClient(), "pods", metav1.NamespaceAll, func(o *metav1.ListOptions){ o.LabelSelector = serialized })`; `cache.NewSharedIndexInformer(lw, &corev1.Pod{}, 0 /* resync */, cache.Indexers{})`; канал `synced`.
- `Start(ctx)`: info-логи «Starting Pods subscription» и «Subscribing to Pods from all namespaces»; `go informer.Run(ctx.Done())`; горутина: `cache.WaitForCacheSync(ctx.Done(), informer.HasSynced)` → `close(synced)`.
- `WaitReady(timeout)`: `select { case <-synced: case <-time.After(timeout): }` — по таймауту proceeds (как `Event.wait(timeout)` в Python).
- `SuitablePods()`: `informer.GetStore().List()` → фильтр `isSuitable`: `pod.Status.Phase == corev1.PodRunning` && `len(pod.Labels) > 0` && хотя бы один контейнер с `_, ok := c.Resources.Limits[corev1.ResourceMemory]; ok` → сортировка по (Namespace, Name).
- Debug-логи проверок (порт Python-debug-строк) — на усмотрение, фразы сохранить.

- [ ] **Step 4: Прогнать тесты**

Run: `go test ./internal/podselector/ -v && gofmt -l . && go vet ./...`
Ожидание: PASS.

- [ ] **Step 5: Коммит**

```bash
git add internal/podselector
git commit -m "feat: port pod selector to Go with client-go informer"
```

---

### Task 5: internal/controller

**Files:**
- Create: `internal/controller/controller.go`, `internal/controller/controller_test.go`

**Interfaces:**
- Consumes: `corev1.Pod`.
- Produces (используется Task 6):
  ```go
  package controller

  type PodSelector interface {
      WaitReady(timeout time.Duration)
      SuitablePods() []*corev1.Pod
  }
  type MetricsAnalyzer interface {
      SelectForEviction(ctx context.Context, pod *corev1.Pod) bool
  }
  type PodEvictor interface {
      Handle(ctx context.Context, pod *corev1.Pod)
  }

  func New(selector PodSelector, analyzer MetricsAnalyzer, evictor PodEvictor, loopDelay time.Duration, runOnce bool, log *slog.Logger) *Controller
  func (c *Controller) LoopBody(ctx context.Context)  // одна итерация
  func (c *Controller) Run(ctx context.Context)       // WaitReady → «Starting loop» → цикл до runOnce или ctx.Done
  ```

- [ ] **Step 1: Написать падающие тесты `controller_test.go`**

Fakes: `fakeSelector` (срез suitable-Pod'ов, счётчик вызовов `SuitablePods`, запись timeout в `WaitReady`), `fakeAnalyzer` (множество имён «выбрать»), `fakeEvictor` (срез handled). Логгер — буферный.

Тесты (порт `tests/test_controller.py` + Review Focus):
- `TestLoopBodyHandlesOnlySelectedInOrder` — Pod'ы a,b,c; analyzer выбирает b,c → handled == [b,c].
- `TestLoopBodyNoSuitableDoesNothing` / `TestLoopBodyNoSelectedDoesNothing` — handled пуст.
- `TestLoopBodyLogsListed` — в логе «Listed 3 Pod(s), where 2 Pod(s) were selected for processing» (Info).
- `TestLoopBodyLogsTimer` — в логе «Loop body took» с уровнем Warn (порт `codetiming.Timer`).
- `TestRunOnceSingleIteration` — runOnce=true: `SuitablePods` вызван ровно 1 раз, `Run` возвращается, в логе «Requested single run, stopping» (Error).
- `TestRunOnceWithNoPods` — runOnce=true, пустой selector: ровно одна итерация, `Run` возвращается без паники (Review Focus #5).
- `TestRunRepeatsUntilCtxDone` — loopDelay=10ms, runOnce=false; fakeSelector на 2-м вызове отменяет ctx → `Run` возвращается; `SuitablePods` вызван 2 раза.
- `TestRunCallsWaitReadyWithLoopDelay` — `WaitReady` вызван один раз с `loopDelay` до первой итерации; в логе «Starting loop» (Error).

- [ ] **Step 2: Убедиться, что тесты падают**

Run: `go test ./internal/controller/ -v`
Ожидание: FAIL — пакет не компилируется.

- [ ] **Step 3: Реализовать `controller.go`**

- `LoopBody`: замерить время; `pods := selector.SuitablePods()`; `selected` — последовательный фильтр `analyzer.SelectForEviction`; для каждого — `evictor.Handle(ctx, pod)`; Info-лог «Listed %d Pod(s), where %d Pod(s) were selected for processing»; по завершении Warn-лог `fmt.Sprintf("Loop body took %.2fs to complete", d.Seconds())`.
- `Run`: `selector.WaitReady(c.loopDelay)`; Error-лог «Starting loop»; цикл: `LoopBody(ctx)`; если runOnce → Error-лог «Requested single run, stopping» + return; иначе `select { case <-timer.C: case <-ctx.Done(): return }` с таймером на `loopDelay` (сон прерываем контекстом).

- [ ] **Step 4: Прогнать тесты**

Run: `go test ./internal/controller/ -v && gofmt -l . && go vet ./...`
Ожидание: PASS.

- [ ] **Step 5: Коммит**

```bash
git add internal/controller
git commit -m "feat: port controller loop to Go"
```

---

### Task 6: internal/kubeconf и cmd/kube-viktor/main.go

**Files:**
- Create: `internal/kubeconf/kubeconf.go`, `internal/kubeconf/kubeconf_test.go`
- Create: `cmd/kube-viktor/main.go`

**Interfaces:**
- Consumes: `config.Load`, `podselector.New/Start/WaitReady`, `podmetricsanalyzer.New`, `podevictor.NewFromClientset`, `controller.New` — все сигнатуры из Tasks 1–5.
- Produces:
  ```go
  package kubeconf

  func Load(kubeconfigFile string) (*rest.Config, error)
  ```
  `kubeconfigFile != ""` → `clientcmd.BuildConfigFromFlags("", file)`; при **любой** ошибке (и при пустом пути) → `rest.InClusterConfig()`; его ошибка возвращается наверх (отклонение №7 спеки: шире, чем Python-ловушка ConfigException).

- [ ] **Step 1: Написать падающие тесты `kubeconf_test.go`**

- `TestLoadValidKubeconfigFile` — минимальный валидный kubeconfig в `t.TempDir()`:
  ```yaml
  apiVersion: v1
  kind: Config
  clusters: [{name: c, cluster: {server: "https://example.invalid:6443"}}]
  contexts: [{name: ctx, context: {cluster: c, user: u}}]
  users: [{name: u, user: {}}]
  current-context: ctx
  ```
  → `Load(path)` без ошибки, конфиг не nil.
- `TestLoadEmptyFallsBackToInCluster` — `Load("")` → ошибка, содержащая «in-cluster» (в тестовом окружении сервис-аккаунта нет; это и доказывает, что fallback сработал).
- `TestLoadMalformedFallsBackToInCluster` — файл с `{invalid yaml` → ошибка содержит «in-cluster» (fallback вместо падения — отклонение №7).

- [ ] **Step 2: Убедиться, что тесты падают**

Run: `go test ./internal/kubeconf/ -v`
Ожидание: FAIL — пакет не компилируется.

- [ ] **Step 3: Реализовать `kubeconf.go`**

По сигнатуре и поведению из блока Interfaces (две строки логики: попытка файла при непустом пути, иначе/при ошибке — in-cluster).

- [ ] **Step 4: Реализовать `cmd/kube-viktor/main.go`**

Тонкая сборка без юнит-тестов (проверяется smoke-шагом Task 7):
```go
func main() {
    cfg, err := config.Load()
    if err != nil { fmt.Fprintln(os.Stderr, "config error:", err); os.Exit(1) }
    log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))
    ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
    defer stop()
    if err := run(ctx, cfg, log); err != nil { log.Error("fatal", "error", err); os.Exit(1) }
}

func run(ctx context.Context, cfg *config.Config, log *slog.Logger) error {
    log.Error("Initializing loop") // Python CRITICAL → Error
    restConfig, err := kubeconf.Load(cfg.KubeconfigFile)
    if err != nil { return err }
    cs, err := kubernetes.NewForConfig(restConfig)
    if err != nil { return err }

    selector := podselector.New(cs, cfg.LabelsSelector, log)
    selector.Start(ctx)

    analyzer := podmetricsanalyzer.New(cfg.PromAddress, cfg.PromQuery, cfg.PromQueryThreshold, cfg.TrustedQueryOverrides, log)

    evictor, err := podevictor.NewFromClientset(cs, cfg.HandleAction, log)
    if err != nil { return err }

    delay := time.Duration(cfg.LoopDelaySeconds) * time.Second
    ctrl := controller.New(selector, analyzer, evictor, delay, cfg.RunOnce, log)
    ctrl.Run(ctx)
    return nil
}
```
(`*podselector.Selector`, `*podmetricsanalyzer.Analyzer`, `*podevictor.Evictor` автоматически удовлетворяют интерфейсам controller.)

- [ ] **Step 5: Прогнать тесты и проверки**

Run: `go test ./... && gofmt -l . && go vet ./... && go build ./...`
Ожидание: всё зелёное.

- [ ] **Step 6: Коммит**

```bash
git add internal/kubeconf cmd
git commit -m "feat: add kubeconfig loading and main wiring"
```

---

### Task 7: Финализация репозитория (Dockerfile, удаление Python, доки)

**Files:**
- Modify: `Dockerfile` (полная замена), `.gitignore`, `docs/quickstart.md`, `deployment/helm/values.yaml`, `deployment/kubernetes/deployment.yml`, `README.md` (только если grep найдёт упоминания Python)
- Delete: `kube-viktor/`, `tests/`, `pytest.ini`, `requirements.txt`, `requirements-dev.txt`

**Interfaces:**
- Consumes: готовые пакеты из Tasks 1–6.
- Produces: — (завершающая задача).

- [ ] **Step 1: Заменить Dockerfile на multi-stage**

```dockerfile
FROM golang:1.22-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
RUN CGO_ENABLED=0 go build -trimpath -o /kube-viktor ./cmd/kube-viktor

FROM alpine:3.20
RUN apk add --no-cache ca-certificates
COPY --from=build /kube-viktor /usr/local/bin/kube-viktor
ENTRYPOINT ["/usr/local/bin/kube-viktor"]
```

- [ ] **Step 2: Удалить Python-артефакты**

```bash
git rm -r kube-viktor tests
git rm pytest.ini requirements.txt requirements-dev.txt
```

- [ ] **Step 3: Обновить доки и манифесты**

- `docs/quickstart.md`, секция «Running locally»: команда запуска →
  ```
  APP_KUBECONFIG_FILE=~/.kube/my-config.yml \
  APP_PROM_ADDRESS=http://localhost:12345/api/v1/query \
  APP_RUN_ONCE=yes \
  APP_HANDLE_ACTION=log \
    go run ./cmd/kube-viktor
  ```
- `deployment/helm/values.yaml` и `deployment/kubernetes/deployment.yml`: комментарий «See kube-viktor/pod_metrics_analyzer.py for example» → «See internal/podmetricsanalyzer/analyzer.go for example».
- `.gitignore`: строку `**/__pycache__` заменить на `/kube-viktor` (артефакт локальной сборки).
- Прогrepать репозиторий: `grep -rn --include='*.md' --include='*.yml' --include='*.yaml' --include='*.tpl' -iE 'python|\.py|kube-viktor/main|pod_metrics_analyzer|pod_selector|pod_evictor|controller\.py' .` — все оставшиеся упоминания Python-реализации поправить по смыслу (mermaid-диаграмма README остаётся валидной: watch никуда не девается; helm tgz не пересобирается — helm CLI отсутствует, релизный шаг отдельно).

- [ ] **Step 4: Финальная верификация**

```bash
gofmt -l .            # пусто
go vet ./...          # чисто
go test ./... -count=1  # все тесты Tasks 1–6 зелёные
go build -o /tmp/opencode/kube-viktor-smoke ./cmd/kube-viktor
/tmp/opencode/kube-viktor-smoke  # smoke: без kubeconfig и без in-cluster → выход с кодом 1 и error-логом, без паники
command -v docker >/dev/null && echo "docker available" || echo "docker unavailable — image build not verified"
```
Ожидание: smoke-запуск завершается ошибкой конфигурации (это корректно вне кластера), не паникует.

- [ ] **Step 5: Коммит**

```bash
git add -A
git commit -m "feat: finalize Go rewrite — Dockerfile, docs, remove Python implementation

helm chart tgz (deployment/helm/charts/kube-viktor-0.1.0.tgz) not repacked:
helm CLI unavailable in this environment; release step is separate."
```

---

## Критерии готовности всего плана

- `go test ./...` покрывает все портируемые сценарии pytest-набора (маппинг — в задачах 2–5); `gofmt`/`go vet` чистые.
- Внешние контракты не изменены: env-имена/дефолты, аннотации, действия, уровни и ключевые фразы логов — по спеке; отклонения — только задокументированные в спеке (№1–8).
- Python-артефакты удалены, Dockerfile и доки ссылаются на Go-реальность.
- Все коммиты — под существующим автором git-конфига.