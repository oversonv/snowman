  Аудит проведён без каких-либо изменений в проекте (go vet
  ./... проходит без ошибок).

  Коротко: формально cmd/snowman в проекте есть
  (snowman/cmd/snowman/main.go:1-11), но он представляет
  собой 11-строчную заглушку, которая вызывает
  snowman.RunCLI(os.Args[1:]). Весь остальной код (44 .go-
  файла, 17 256 строк) лежит в одном плоском корневом
  пакете package snowman без internal/.

  В snowman/docs/ARCHITECTURE.md:5-7 это зафиксировано как
  временный компромисс, а в строках 48–64 уже намечена
  структура internal/. Но просто «разложить файлы по
  папкам» сейчас нельзя — этому мешают конкретные нарушения
  логики и направления зависимостей.
  ──────
  1. Нарушение направления зависимостей (главный блокер для
  internal/)

  В snowman/docs/ARCHITECTURE.md:40-46 заявлено
  направление:
  cmd/snowman -> CLI -> operations -> repository / archive
  / store / transaction, и отдельно указано, что
  низкоуровневые компоненты не должны зависеть от CLI. На
  деле это правило нарушено:

  • Скрытая глобалка CLI вместо context.Context:
  snowman/cli.go:15-44 хранит контекст вызова в пакетной
  переменной cliContextState (и сериализует вызовы через
  cliInvocationMu). К этой глобалке напрямую обращаются
  низкоуровневые слои:
      • репозиторий: snowman/apt.go:207,
      snowman/repository.go:180 (currentCLIContext()), а
      также snowman/repository.go:331-341 (cliRepoCacheKey
      и currentPlanControl().dryRun);
      • архиватор: snowman/deb.go:348 (currentCLIContext());
      • конфигурация: snowman/settings.go:49,
      snowman/settings.go:63, snowman/settings.go:77
      проверяют currentPlanControl().dryRun при чтении
      настроек.
      При выносе config, repository или archive в internal/
      это сразу даст циклические или обратные зависимости
      на CLI.
  • Состояние CLI-флагов спрятано в maintenance.go:
  snowman/maintenance.go:12-23 объявляет cliPlanControlKey,
  cliPlanControl и currentPlanControl(), которыми
  пользуются cli.go, operations.go, settings.go и
  repository.go.
  ──────
  2. Смешение логики и UI (прямая печать в stdout вне
  cli/output)

  Вся презентационная логика и цветовое оформление (uvText,
  uvAccent, uvDim, styleUsage, fmt.Printf) размазаны по
  доменным/сервисным файлам:

  • snowman/profiles.go:356-377 (renderProfileGenerations)
  и snowman/profiles.go:568-583 напрямую форматируют и
  печатают списки в stdout.
  • snowman/inspect.go:40-47 и snowman/inspect.go:196-241
  смешивают поиск владельцев/файлов/зависимостей с json.
  NewEncoder(os.Stdout) и цветным выводом в терминал.
  • snowman/maintenance.go:43-68
  (confirmTransactionChanges) и
  snowman/maintenance.go:86-150 (runDoctor) совмещают
  системные проверки с интерактивным чтением os.Stdin и
  выводом в os.Stdout.
  ──────
  3. Перегруженные «god»-файлы и размытые границы

  Из-за плоского пакета логика свалилась в несколько
  огромных файлов, а рядом лежат микрофайлы на 6–50 строк:

  • snowman/operations.go (1630 строк): здесь одновременно
  лежат резолвер зависимостей, скачивание пакетов,
  сборка/коммит транзакций, проверка системного dpkg
  (systemPackageVersion), все сценарии env*/profiles
  update/freeze и мутация структуры Settings (cloneSettings,
  setEnabledPackage, removeEnabledPackage).
  • snowman/settings.go (1063 строки): кроме моделей и
  channels.json сюда попали инициализация/миграция
  (ensureConfiguration), операции над каналами
  (channelInstallMany, channelRemoveMany), работа с файлами
  профилей (дублируя/деля домен с snowman/profiles.go на
  587 строк и snowman/generation.go на 306 строк), а также
  ручной парсер/нормализатор старого TOML.
  • snowman/transaction.go (1120 строк): кроме
  журнала/отката транзакций содержит логику миграции и
  сверки симлинков команд (migrateLegacyCommandLinks,
  reconcileCommandLinks), хотя работа с лаунчерами вынесена
  в отдельный snowman/launchers.go.
  • Обратная крайность — мелкая нарезка в корне:
  snowman/runtime.go (6 строк, 2 константы),
  snowman/lock.go (30 строк), snowman/fetcher.go (39 строк),
  snowman/metadata.go (52 строки).
  • Лишний публичный API корня: кроме RunCLI из корневого
  пакета экспортированы 17 типов (Database, Settings,
  InstalledPackage, RepositoryIndex и т.д.), хотя внешнему
  пользователю они не нужны.
  ──────
  4. Рассинхрон документации, тестов и «мусор» в дереве
  репозитория

  • Устаревший ARCHITECTURE.md:
      • в таблице ответственности
      (snowman/docs/ARCHITECTURE.md:9-17) не упомянуты
      generation.go, launchers.go, maintenance.go, inspect.
      go, debug.go, version.go;
      • в конце документа (snowman/docs/ARCHITECTURE.md:66)
      переход на сторонний TOML-парсер указан как будущая
      задача, хотя github.com/pelletier/go-toml/v2 уже есть
      в snowman/go.mod:5 и используется в snowman/deb.go:24,
      snowman/package.go:16 и snowman/settings.go:15
      (параллельно с остатками ручного парсера в settings.
      go).
  • snowman/architecture_rules_test.go: проверяет только 5
  закрытых багов из прошлого аудита и два AST-правила
  (regexp.Compile, exec.Command), но не контролирует
  границы слоёв или обратные вызовы в CLI.
  • Корневой каталог перегружен артефактами разработки: в
  дереве лежат .audit/, reports/, plan.md, snowman.json,
  docs/superpowers/, а также releases/ с бинарниками общим
  весом ~25 МБ (snowman-android-arm64, snowman-linux-amd64,
  snowman-linux-arm64).
