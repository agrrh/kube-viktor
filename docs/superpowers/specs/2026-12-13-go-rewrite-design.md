# Дизайн: переписывание kube-viktor на Go

Дата: 2026-12-13
Ветка: refactor/go-to-go
Статус: согласован (2026-12-13)

## Назначение и зачем

kube-viktor — простой контроллер: следит за Pod'ами по label-селектору через watch, сверяет memory usage с лимитом через Prometheus и до прихода OOM выполняет для «горячих» Pod'ов настроенное действие (`log` / `evict` / `delete`). Сейчас реализация на Python (~450 строк + pytest-набор). Цель — переписать реализацию на Go, полностью сохранив внешние контракты.

Решение пользователя: внешние контракты (env-переменные, аннотации, действия, наблюдаемое поведение) сохраняются 1:1, внутренняя реализация — идиоматичная для Go.

## Цели

- Поведение 1:1 с текущей Python-реализацией во всём, что видно снаружи: переменные окружения `APP_*`, аннотации Pod'ов, набор действий, реакции на ошибки, ключевые сообщения логов (по смыслу и уровню).
- Идиоматичная внутренняя реализация: client-go (informer вместо ручного watch-потока), context, `log/slog`, `go test`.
- Перенести тестовое покрытие: все сценарии pytest-набора → `go test`.
- Обновить Dockerfile и документы/манифесты, ссылающиеся на Python-файлы.

## Не-цели

- Не менять внешний интерфейс (env / аннотации / действия).
- Не вводить CRD, controller-runtime, operator-framework.
- Не менять RBAC и helm-шаблоны по функциональности (допустимы только комментарии и ссылки на Python-файлы).
- Не добавлять leader election (в Python её нет; TODO остаётся TODO).
- Не бампать версии chart/image и не публиковать релизы (это отдельное решение).

## Анти-цели

- Тихое изменение семантики (другой уровень логов по умолчанию, «улучшенная» обработка +Inf/NaN, другие значения по умолчанию).
- Поддержка >1 реплики (манифесты явно говорят, что пока не работает).

## Ограничения

- В окружении Go 1.22.2; module proxy доступен (проверено: `k8s.io/client-go@v0.31.3` скачивается и совместим с Go 1.22).
- Автор коммитов не менять: использовать существующий git config (Kirill K), не передавать `--author`, не править конфиг.
- Внешние контракты зафиксированы в `deployment/helm/values.yaml`, `deployment/kubernetes/*`, `docs/` — они источник истины по env-именам и дефолтам.

## Подходы

1. **Точная транслитерация 1:1** (потоки, ручной watch-цикл с retry, requests-стиль HTTP). Отклонён: не идиоматично, заново реализует то, что client-go делает лучше и надёжнее (relist при 410, backoff, дельта-обработка).
2. **Идиоматичный Go с сохранением внешнего контракта**: client-go SharedIndexInformer, context + signal handling, `log/slog`, `go test` с fake clientset и httptest. **Выбран.**
3. **Полный переход на controller-runtime + CRD.** Отклонён: меняет внешний контракт (конфиг через CRD вместо env/аннотаций), выходит за рамки задачи.

## Архитектура

Модуль: `github.com/agrrh/kube-viktor`, go 1.22.

```
cmd/kube-viktor/main.go        — парсинг env, настройка логирования, сборка компонентов, запуск
internal/config/               — env → структура Config (отдельно от main, чтобы тестировать)
internal/controller/           — цикл: suitable pods → analyzer → evictor; таймер итерации
internal/podselector/          — informer по Pod'ам + фильтр suitable
internal/podmetricsanalyzer/   — Prometheus-анализ, аннотации, trusted-переопределения
internal/podevictor/           — выбор действия и его выполнение
```

Имена пакетов близки к Python-модулям для трассируемости. Точная раскладка файлов — на усмотрение билдера.

Зависимости: `k8s.io/client-go`, `k8s.io/api`, `k8s.io/apimachinery` (v0.31.3) и только стандартная библиотека (HTTP — `net/http`, JSON — `encoding/json`, regexp — `regexp`, логи — `log/slog`).

## Внешние контракты (точная спецификация)

### Переменные окружения

| Переменная | Дефолт | Разбор |
|---|---|---|
| `APP_RUN_ONCE` | `""` | truthy-множество `{"1","yes","true","on"}`, регистронезависимо; иначе false |
| `APP_LOOP_DELAY` | `"15"` | int; ошибка разбора **или значение < 0** → фатальный выход (Python: ошибка → traceback; `< 0` → ValueError на первом sleep; см. отклонение №8) |
| `APP_KUBECONFIG_FILE` | `""` | если непусто и грузится — использовать; **любая** ошибка загрузки → fallback на in-cluster; если и он не грузится → фатально |
| `APP_LABELS_SELECTOR` | `"{}"` | JSON-объект; значения **любого** типа сериализуются как в Python (`f"{k}={v}"`, число `1` → `app=1`); ошибка JSON-синтаксиса → фатально; валидный JSON не-объекта (список/строка/null) → фатально (отклонение, см. ниже); сериализация в `k=v,k2=v2` для watch |
| `APP_HANDLE_ACTION` | `"log"` | валидно только `{log, evict, delete}`; иначе фатально (в Python — TypeError в конструкторе PodEvictor внутри run_loop) |
| `APP_PROM_ADDRESS` | `http://prometheus.metrics.svc:9090/api/v1/query` | строка как есть |
| `APP_PROM_QUERY` | `""` | пустая строка → встроенный DEFAULT_PROM_QUERY; иначе используется как есть |
| `APP_PROM_QUERY_THRESHOLD` | `"0.8"` | float; ошибка → фатально |
| `APP_TRUSTED_QUERY_OVERRIDES` | `"[]"` | JSON-массив строк; ошибка JSON → фатально; некорректные элементы → error-лог + пропуск (см. ниже) |
| `APP_LOG_VERBOSE` | `""` | **любая непустая строка** включает INFO (truthiness строк в Python, включая `"0"`) |
| `APP_LOG_DEBUG` | `""` | любая непустая строка включает DEBUG; DEBUG приоритетнее VERBOSE |

Уровень логов по умолчанию — WARNING (аналог `logging.basicConfig(level=WARNING)`).

DEFAULT_PROM_QUERY (сохранить пробелы/переносы и экранирование `{{ }}` как в Python):

```
        sum(
            container_memory_usage_bytes{{namespace="{namespace}",pod="{name}",container!="POD"}}
            /
            container_spec_memory_limit_bytes
        ) by (namespace, pod)
```

### Аннотации Pod

- `kube-viktor.agrrh.com/handle-action` — переопределение действия; пустое/отсутствует → default; невалидное значение → error-лог + default.
- `kube-viktor.agrrh.com/metric-query` — переопределение PromQL-запроса; учитывается **только** для trusted-Pod'ов; иначе warning-лог + базовый запрос.
- `kube-viktor.agrrh.com/metric-threshold` — переопределение порога; невалидный float → error-лог + default.

### Trusted-переопределения запроса

Элементы `APP_TRUSTED_QUERY_OVERRIDES` — строки вида `namespace-regex/pod-regex` (делятся по **первому** `/`). Обе части — регулярные выражения, сопоставление как fullmatch (в Go — обёртка `\A(?:...)\z`). Некорректный элемент (не строка, нет `/`, невалидный regex) → error-лог по смыслу как в Python + пропуск элемента.

Разбор массива — **`[]any` (или `[]json.RawMessage`), а не `[]string`**: каждый элемент валидируется отдельно, и не-строковый элемент (например, `42`) даёт error-лог + пропуск, ровно как `isinstance(pattern, str)` в Python. Фатальной является только ошибка JSON-синтаксиса всего значения (как `json.loads` в `main.py`).

### Форматирование запроса

Строка запроса форматируется подстановкой `{name}` и `{namespace}`; `{{` и `}}` → литеральные `{` и `}`. Любой иной синтаксис `{...}` → ошибка форматирования → Pod не выбран, **HTTP-запрос не выполняется** (зеркалит исключение `str.format` в Python).

### Ответ Prometheus

**HTTP-статус ответа намеренно игнорируется** (зеркалит `requests`: Python никогда не проверял статус) — тело парсится всегда. Практически: 400/422 с телом `{"status":"error"}` (как Prometheus отвечает на битый PromQL) → Pod не выбран **без** error-лога; не-JSON тело → error-лог декодирования.

- Ошибка транспорта/JSON-декодирования → error-лог, Pod не выбран.
- `status != "success"` → Pod не выбран.
- Пустой `result` или отсутствие `data` → Pod не выбран.
- Элемент `value` — массив `[timestamp, "string"]`; парсинг float; ошибка → error-лог, Pod не выбран.
- `+Inf` → info-лог «has +Inf value, skipping», Pod не выбран.
- `NaN`: в Python `nan > threshold` = false → не выбран; в Go так же (`ParseFloat("NaN")` успешен, `IsInf` false).
- Сравнение строгое: `value > threshold` → Pod выбран (warning-лог `ns/name: value > threshold`).
- При нескольких метриках: первая же превысившая порог выбирает Pod; если ни одна — не выбран.

### Действия

- `log` — только warning-лог `Performing LOG action: ns/name`.
- `evict` — создать объект policy/v1 `Eviction` (metadata: name и namespace Pod'а); ошибка API → error-лог, не паника.
- `delete` — удалить Pod (core/v1, без явных опций — как в Python, стандартный grace period); ошибка API → error-лог, не паника.

### Цикл

- `run_once=true` → одна итерация и выход.
- Иначе — итерация + сон `APP_LOOP_DELAY` секунд, бесконечно.
- Тело итерации: получить suitable Pod'ы → **последовательно** проанализировать каждый → последовательно обработать выбранных → info-лог `Listed N Pod(s), where M Pod(s) were selected for processing`.
- Таймер тела итерации: warning-лог `Loop body took X.XXs to complete` (аналог `codetiming.Timer`).
- Обработка последовательная (как в Python); распараллеливание — не в этой задаче.

### Suitable Pod (фильтр применяется при итерации, не при watch)

- `Status.Phase == Running`;
- labels непусты;
- хотя бы один контейнер с непустым лимитом memory (`limits["memory"]` присутствует и не пустая строка).

## Внутренние решения (Go-идиоматика)

1. **PodSelector → SharedIndexInformer** с LabelSelector из конфига, все namespaces, `resyncPeriod=0` (чистый watch без периодического resync — как в Python). Store вместо ручного map с lock; uid-ключ — внутренняя деталь Python, снаружи не видна.
2. **Готовность**: вместо Python-события «первое ADDED/MODIFIED» — `cache.WaitForCacheSync` с таймаутом `loop_delay`; по истечении таймаута цикл начинается в любом случае (как `Event.wait(timeout)`).
3. **Переподписка на ошибку watch** (раз в 5s в Python) → reflector client-go с собственным relist при 410 и backoff.
4. **Загрузка kube-конфига**: если `APP_KUBECONFIG_FILE` непусто — `clientcmd.BuildConfigFromFlags("", file)`; при **любой** ошибке — `rest.InClusterConfig()`; при ошибке — фатальный выход. (В Python: `load_kube_config("")`/битый путь бросает ConfigException → incluster. Уширение fallback отмечено как отклонение, см. ниже.)
5. **Логи**: `log/slog`. Уровни: default=warn, verbose=info, debug=debug. Python-уровень CRITICAL (стартовые сообщения «Initializing loop», «Starting loop», «Requested single run, stopping») → Error с теми же текстами. Ключевые фразы остальных сообщений сохранить по смыслу и уровню; структура записи — slog-овская (атрибуты), это внутреннее.
6. **Останов**: `signal.NotifyContext` (SIGINT/SIGTERM) → отмена контекста, остановка informer'а. В Python graceful-shutdown не было (daemon-потоки); это улучшение, на контракты не влияет.
7. **HTTP к Prometheus**: `net/http` + `encoding/json`, собственный тип ответа (`value` — `[float, string]`). Без таймаута — как в Python (requests без timeout).
8. **Парсинг env** — в `internal/config` функцией вида `Load() (*Config, error)`; `main` только логирует ошибку и выходит.
9. **Конструктор PodEvictor** валидирует default action и возвращает error (вместо TypeError).
10. **Порядок ключей label-селектора**: сортировка ключей (семантика Kubernetes API от порядка не зависит; в Python — порядок из JSON). Мелкое отклонение, задокументировано.

## Осознанные отклонения (минимально видимы снаружи)

1. **Ноль подходящих Pod'ов**: Python ждёт полный `loop_delay` перед первой итерацией (ready-событие не выставляется); Go стартует итерацию сразу после успешной cache sync. Назначение `wait_until_ready` — дать watch наполниться; Go-вариант делает это точнее.
2. **Формат строк логов**: slog structured-записи вместо f-строк; текст ключевых сообщений сохранён по смыслу и уровню.
3. **Сортировка ключей селектора** (см. п. 10 выше).
4. **Graceful shutdown по сигналам.**
5. **Dockerfile**: multi-stage (`golang:1.22-alpine` → `alpine:3.20` + ca-certificates), бинарник `/usr/local/bin/kube-viktor`, ENTRYPOINT на бинарник. Образ остаётся alpine-семейства, как исходно; Python-базовый образ уходит.
6. **`APP_LABELS_SELECTOR` не-объекта**: валидный JSON другого shape (список, строка, null) → фатальный выход на старте с внятной ошибкой. В Python процесс жил бы вечно: watch-поток каждые 5s логировал бы AttributeError, Pod'ов — ноль. Поведение для рабочего кейса (объект со строковыми значениями) сохранено 1:1; рендер не-строчных значений — см. отклонение 9.
7. **Шире fallback kubeconfig → in-cluster**: Go переходит на in-cluster при **любой** ошибке загрузки файла; Python ловил только `ConfigException`, и испорченный YAML kubeconfig ронял процесс без fallback. Realistic-деплои (пустой `APP_KUBECONFIG_FILE` в кластере) не затронуты.
8. **Отрицательный `APP_LOOP_DELAY`**: Python парсил int без проверки и падал с ValueError на первом же `time.sleep(-N)`; Go отклоняет отрицательное значение на старте (фатально), чтобы не зациклиться на мгновенных итерациях.
9. **Рендер не-строчных значений label-селектора**: значения из `APP_LABELS_SELECTOR` форматируются через `fmt.Sprint` (Go-идиоматика), а не f-строкой Python. Для строковых значений и целых литералов результат идентичен Python (`1` → `app=1`); расхождение только для патологических входов: bool (`true` vs `True`), null (`<nil>` vs `None`), float-литералы с дробной/экспоненциальной частью (`1` vs `1.0`), целые > 2^53 (потеря точности float64). Полная 1:1-точность потребовала бы произвольной точности int и Python-float-repr — несоразмерно: Kubernetes-селектор есть набор пар ключ=значение, не-строчные значения практического смысла не имеют.

## Изменения в репозитории

- **Удалить**: `kube-viktor/` (Python), `tests/` (pytest), `pytest.ini`, `requirements.txt`, `requirements-dev.txt`.
- **Добавить**: `go.mod`, `go.sum`, `cmd/`, `internal/`, новый `Dockerfile`, тесты `*_test.go` рядом с пакетами.
- **Обновить**: `docs/quickstart.md` (локальный запуск: `go run ./cmd/kube-viktor` или собранный бинарник), `deployment/helm/values.yaml` и `deployment/kubernetes/deployment.yml` (комментарии со ссылками на `.py`-файлы), `README.md` — прогrepать на упоминания Python (mermaid-диаграмма остаётся валидной: watch никуда не девается).
- **helm chart tgz** (`deployment/helm/charts/kube-viktor-0.1.0.tgz`): для пересборки нужен helm CLI; если его нет — оставить как есть и отметить в commit message (релизный шаг — отдельно).

## Тестирование

Портировать все сценарии pytest-набора на `go test` (table-driven):

- **config**: дефолты всех переменных; truthy-набор RUN_ONCE (`yes`, `YES`, `1`, `true`, `True`, `on` → true; `no`, `false`, `0`, `""`, `mayber` → false); уровни логов (default/verbose/debug, приоритет debug); невалидные int/float/JSON → ошибка.
- **controller**: обрабатываются только выбранные Pod'ы, в порядке; пустые случаи (нет suitable / нет выбранных); `run_once` — ровно одна итерация; сон между итерациями; fallback kubeconfig → incluster.
- **podselector**: только полностью suitable выбираются (без labels / не Running / без memory limits / только cpu limits / без контейнеров — не выбираются); suitable, если memory limits есть у любого из контейнеров; DELETED забываем Pod; удаление неизвестного Pod'а безвредно; MODIFIED перезаписывает; неизвестные типы событий не ломают; сериализация селектора; пустой селектор → пустая строка.
- **podmetricsanalyzer**: форматирование дефолтного и кастомного запроса ( `{name}`/`{namespace}`, экранирование); битый формат → запроса нет; строгое сравнение с порогом (равно — не выбрано; меньше — не выбрано); несколько метрик (першая превысившая выигрывает); ошибки Prometheus (не-success, ошибка соединения, не-JSON, пустой result, нет data); +Inf; не-число; отсутствие поля value; query-аннотация игнорируется для untrusted и используется для trusted; fullmatch-семантика паттернов (частичное совпадение не trusted; между namespace не течёт); мусор в trusted-списке пропускается; threshold-аннотация (снижает/поднимает порог; мусор → default).
- **podevictor**: Pod без аннотаций → default; невалидный default → ошибка конструктора с упоминанием всех действий; `log` не трогает API; `evict` создаёт Eviction с правильными metadata; `delete` удаляет Pod; аннотация переопределяет default; неизвестное/пустое значение аннотации → default; ошибки API (409, 404) логируются, не всплывают.

Инфраструктура тестов: `k8s.io/client-go/kubernetes/fake` для selector/evictor; `httptest.Server` для Prometheus; интерфейсы для selector/analyzer/evictor в controller-тестах.

## Что остаётся на усмотрение билдера

- Точная раскладка internal/-пакетов и имён файлов (предложенная схема — ориентир, не догма).
- Детали тестовых хелперов и fake-объектов.
- Точные формулировки slog-сообщений (важно: ключевые фразы и уровни).
- Пересборка helm tgz, если helm CLI недоступен (оставить как есть и отметить).
- Пин версии client-go внутри ветки 1.31 (v0.31.3 проверена; допустимо соседнее обновление).