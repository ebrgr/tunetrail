# Scripts

## Suíte e2e

`make e2e` constrói o binário e roda `scripts/e2e.py`, que executa as jornadas de ponta a ponta contra o binário real, cada uma com servidores em `127.0.0.1`, dados fictícios em diretório descartável e serviços externos desligados. Nenhuma lê `.env` nem o banco operacional. A suíte faz parte de `make check`, portanto do CI e de `make issue.review`, `issue.merge` e `release`.

```sh
make e2e                                               # todas as jornadas, duas simultâneas
make e2e E2E_JOBS=1                                     # execução sequencial
python3 scripts/e2e.py --list                          # o que cada jornada cobre
python3 scripts/e2e.py --binary ./tunetrail --only admin public
```

| Jornada | Script |
| --- | --- |
| multiuser | `validate_multiuser.py` (também a biblioteca `Server` usada pelos demais) |
| admin | `validate_admin_webui.py` |
| public | `validate_webui.py` |
| permissions | `validate_permissions.py` |
| isolation | `validate_isolation.py` |
| migration | `validate_migration.py` |
| schema-refusal | `validate_schema_refusal.py` |
| standalone | `validate_standalone.py` |
| legacy-env | `validate_standalone.py --legacy-env` (nomes `KOITO_*` descontinuados ainda iniciam, com aviso) |
| shutdown | `validate_shutdown.py` |
| vscode | `test_vscode_launch.py` |
| tools | `test_e2e.py`, `test_version.py`, `test_issue.py`, `test_issue_github.py`, `test_roadmap06_fixture.py`, `test_demo.py`, `test_idle_cpu.py`, `test_scale_audit.py` |

O limite de concorrência também pode ser ajustado com `--jobs N` no script. Cada jornada deve usar diretórios descartáveis e portas efêmeras. O `make check` executa a suíte Go completa uma vez e mantém os testes sensíveis a assets sem cache. O `make ui.check` continua incluindo os testes Go específicos da interface.

Uma falha intermitente com "address already in use" pode indicar que outro processo ocupou a porta entre sua seleção e a abertura do servidor, e `E2E_JOBS=1` evita a disputa entre jornadas.

Para acrescentar uma jornada, crie o script com `--binary` e diretório descartável e registre-o em `JOURNEYS` no `e2e.py`. Não use número de issue no nome: o histórico fica na tarefa.

## Servidor de demonstração (`make demo`)

`make demo` sobe, em segundo plano, um servidor de teste para revisão visual: pasta temporária (`$TMPDIR/tunetrail-demo`), banco novo com 3 perfis fictícios (`ana`, `bruno`, `carla`), 14 artistas, álbuns, faixas, ~2000 escutas em 13 meses e capas geradas (`cmd/demo-covers`; algumas ficam sem capa de propósito), em `127.0.0.1:14180` (`DEMO_PORT=N` troca; nunca 4110). Reaproveita as migrações e o hash de senha de `roadmap05_fixture.py` e a lista de variáveis limpas de `validate_multiuser.py`.

```sh
make demo        # constrói, popula, sobe e imprime endereço, login e dicas
make demo.stop   # encerra o servidor e apaga a pasta temporária
python3 scripts/demo.py status
```

- **Login:** `ana` / `validation-password` em `/admin` (a única conta que entra; `bruno` e `carla` são perfis públicos). Perfil: avatar no canto superior esquerdo ou `/<slug>`. Tema e idioma: botão de paleta na barra de navegação.
- **Isolamento:** o ambiente do processo é limpo de qualquer `TUNETRAIL_*`/`KOITO_*` do `.env`; `TUNETRAIL_CONFIG_DIR` aponta para a pasta temporária, então `.local/tunetrail` e o `conf.toml` reais não são lidos nem escritos.
- **Sem rede externa:** MusicBrainz, Deezer, Cover Art Archive, enriquecimento, backfill de mídia na partida, notícias e importações ficam desligados; o processo só escuta em loopback.
- `make demo` com o demo já rodando só reimprime os dados; `make demo.stop` só apaga uma pasta que tenha a marca `.tunetrail-demo`. Os dados são os mesmos a cada execução (semente fixa), com datas relativas a hoje. Testes: `test_demo.py` (parte da jornada `tools`).

## CPU em repouso (`idle_cpu.py`)

`idle_cpu.py` mede o tempo de CPU do processo do servidor por tempo decorrido, em janelas repetidas de 60 s (#58). Não faz parte do `make check`: leva alguns minutos e precisa da máquina quieta (não rode builds nem testes durante as janelas; a carga média fica registrada em cada linha).

```sh
python3 scripts/idle_cpu.py run                       # constrói, sobe três servidores descartáveis e mede (cerca de 4 min)
python3 scripts/idle_cpu.py run --windows 3 --output relatorio.json
IDLE_CPU_PASSWORD=... python3 scripts/idle_cpu.py attach --port 4110 --user NOME   # servidor já em execução
```

- **`run`** sobe um servidor por estado da fila, lado a lado: `active` (enriquecimento processando no ritmo padrão), `drained` (tudo concluído, nenhuma nova tentativa) e `failed` (todas as consultas falharam e a nova tentativa só vence em duas horas). Cada um recebe escutas fictícias pela API ListenBrainz (`--listens`, `--tracks`; a admissão é de cerca de 32 por segundo) e a única fonte ligada é o MusicBrainz, apontado para um substituto dentro do próprio script. Nada sai da máquina e nem `.env` nem `.local/tunetrail` são lidos. Os estados ociosos são preparados em ritmo acelerado e reiniciados com a configuração padrão antes de medir.
- Cada estado é medido primeiro sem cliente e depois com uma página de perfil em "all time" aberta e quieta, com o fluxo de eventos conectado. No fim, uma escuta nova é enviada aos servidores ociosos e o script cronometra até a primeira consulta à fonte.
- **`attach`** acha o processo pela porta, entra com a conta indicada, lê a página de Saúde, abre a página do perfil e sai. Não envia escutas nem altera nada; a senha vem de `IDLE_CPU_PASSWORD` ou de um prompt e o cookie fica só em memória. A linha de cada janela lista os outros clientes conectados à porta.
- O modo `run` usa logs JSON em nível debug para relatar comandos SQL, passos e motivos de despertar por worker (#65), além das métricas do sistema operacional. Cada amostra soma os blocos de 60 s que terminaram dentro da janela, com a duração coberta indicada. O modo `attach` pode ler os blocos de um servidor já em debug com `--log CAMINHO`.
- Alvo: 1% de um núcleo nos estados ociosos (`--target`), julgado pela mediana das janelas; o `active` serve de contraste e não é julgado. O script sai com erro se um estado ocioso ficar acima do alvo, se uma janela sair do estado (fila que voltou a andar, nova tentativa vencida, servidor reiniciado) ou se o despertar passar de `--wake-limit`.
- Testes: `test_idle_cpu.py` (parte da jornada `tools`).

## Auditoria de escala (`scale_audit.py`)

`scale_audit.py` cronometra todas as páginas e leituras JSON do servidor sobre um histórico grande gerado (#30) e aponta as que passam do orçamento. Não faz parte do `make check`: leva alguns minutos e precisa da máquina quieta (não rode builds nem testes durante a medição; a carga média fica registrada no relatório).

```
python3 scripts/scale_audit.py                                    # constrói, gera o histórico, descobre as rotas e mede
python3 scripts/scale_audit.py --output relatorio.json --markdown rotas.md
python3 scripts/scale_audit.py --keep /tmp/auditoria              # guarda o banco descartável para inspecionar depois
python3 scripts/scale_audit.py --only '/ana/artist' --listens 5000 --tracks 1500   # ensaio rápido; não confere a cobertura
```

- **Histórico.** O servidor cria o banco com as próprias migrações e admite seis escutas pela API ListenBrainz. Depois é parado e o script copia as linhas que ele gravou, com outros nomes e horários, direto nesse banco: por padrão 45.000 escutas em dois perfis (`ana`, 30 mil enviadas uma a uma ao longo de seis anos; `bruno`, 15 mil importadas no último mês), 12.000 faixas, todas ouvidas, e uma tarefa de enriquecimento pendente por escuta. Pela API seriam cerca de 23 minutos (32 escutas por segundo). A geração confere que as linhas geradas deixam vazias as mesmas colunas das linhas gravadas pelo servidor e que nenhuma referência ficou quebrada. Os dados são fictícios e a semente é fixa; as datas são relativas a hoje.
- **Servidor.** Porta livre em loopback, pasta de dados descartável, e a única fonte ligada é o MusicBrainz, apontado para um substituto dentro do script (a fila de enriquecimento só existe com uma fonte configurada; o substituto responde "nada encontrado", então a fila anda no ritmo padrão durante a medição). Nada sai da máquina e nem `.env` nem `.local/tunetrail` são lidos.
- **Rotas.** As leituras JSON saem dos registros de `engine/routes.go`. Os documentos ficam atrás de um curinga, então são achados seguindo os links das páginas como administrador, a partir das palavras de rota das listas de páginas (`webui.IsPage`, `httpx.IsAdminPage` e as funções que elas usam). Endereços que só mudam a linha escolhida (ids, página, datas) contam como um só; os períodos curtos são pedidos uma vez por página e todas as visões são pedidas sobre o histórico inteiro. Toda palavra de rota e todo registro tem de terminar pedido ou excluído com motivo (`EXCLUDED`, `NOT_PAGES`); se não, a execução falha, e assim uma rota nova não é pulada em silêncio. O que não tem link (busca, fragmentos) está em `SEARCHES`, `FRAGMENTS` e `QUERIES`.
- **Medição.** Um processo novo por identidade. Cada endereço é pedido uma vez (frio) e depois `--repeat` vezes (padrão 3) com os outros endereços no meio; o valor repetido é a mediana. O visitante pede tudo; o administrador pede o que foi recusado ao visitante, as leituras JSON com a chave de API e um endereço de cada outra página. Só são enviados `GET`, e o login é o único formulário. Um endereço que só respondeu acima de `--slow` segundos (padrão 2) é repetido uma vez só.
- **Orçamento** por tipo de página (`BUDGETS`, em ms, frio / repetido): páginas 1000 / 300, leituras JSON 500 / 150, downloads do histórico inteiro e cartões 5000 / 5000. O script sai com erro se algum pedido passar do orçamento, se uma rota só respondeu erro, se uma página tem link para um endereço que responde erro ou se algo conhecido pelo roteador não foi pedido.
- **Relatório.** Os caminhos acima do orçamento primeiro, depois a mediana por tipo de página e a tabela dos pedidos, do mais lento ao mais rápido (`--top`; `--markdown` grava todos, `--output` grava o JSON completo).
- **Comandos SQL.** A medição roda em nível `warn`. Depois o script repete em nível `trace` os pedidos acima do orçamento, associa o SQL pelo ID de resposta e mostra `EXPLAIN QUERY PLAN` no banco fictício em modo somente leitura, com parâmetros neutros (#65). Os tempos SQL são da repetição. `--keep` preserva o banco e o log descartáveis para inspeção.
- Testes: `test_scale_audit.py` (parte da jornada `tools`).

## Ferramentas manuais

- `validate_container.py --image <imagem>` — sobe a imagem Docker com volume novo; exige Docker.
- `validate_schema_refusal.py --binary ./tunetrail` — também na suíte; monta fixtures mínimas de linhagem sem a marca consolidada para cada versão de desenvolvimento (3 a 33), com dados confirmados no WAL, e confere 62 recusas pelo servidor real (os dois nomes de banco) sem alterar um byte. Não depende das migrações históricas.
- `validate_upgrade.py` — atualização sobre uma **cópia somente leitura** de um banco legado; nunca aponte para o banco em uso.
- `validate_rollback.py --binary ./tunetrail --previous-binary <build 0.5>` — rollback para a última versão que lê `koito.db` e volta a partir do `.bak`, em dados fictícios (instruções de build no próprio script).
- `serve_roadmap06.py --binary ./tunetrail --work-dir <novo>` — mantém um servidor com a fixture fictícia para capturas.
- `capture_admin_webui.cjs` — capturas da administração em navegador.
- `validate_listen_dialogs.cjs <origem descartável> <evidências> <banco descartável>` — verifica confirmação e detalhes de escutas nas cinco superfícies de histórico, Yuu/Pearl, desktop/celular, foco/Tab/Esc, rede, exclusão, contagens, estado vazio, fallback sem JavaScript e expiração real da sessão; requer fixture nova de `serve_roadmap06.py` e `PLAYWRIGHT_MODULE`. O banco deve estar em `/tmp/tunetrail-141-*`; nunca use dados operacionais.
- `validate_media_dialogs.cjs <origem descartável> <diretório de evidências>` — verifica barra, diálogos, foco, atualização de cabeçalho/capa, rede, sessão e histórico em Chrome. Usa a fixture de `serve_roadmap06.py`; `PLAYWRIGHT_MODULE` indica o Playwright instalado. A comparação opcional com Koito em 4111 requer `REFERENCE_USER` e `REFERENCE_PASSWORD` em memória e faz somente login e capturas, sem mutações.
- `validate_profile_delete.cjs <origem descartável> <evidências> <fixture/go/tunetrail.db>` — exclusão por perfil em Chrome: contagem, isolamento, colaboração, navegação, foco/Esc, rede e sessão, com capturas Yuu/Pearl desktop/celular; exige fixture nova de `serve_roadmap06.py`.
- `validate_media_dialog_refinements.cjs <origem descartável> <evidências>` — testa temas/contraste, fuso opcional, tooltips e buscas dinâmicas de artista/mesclagem; exige fixture nova por execução e os mesmos módulos/variáveis de referência do script anterior. Captura os diálogos em Yuu/Pearl e desktop/celular; no Koito faz apenas leitura e seleção de revisão, sem confirmar alterações.

Nomes antigos dos scripts mantidos (ISSUE-063):

| Antes | Agora |
| --- | --- |
| `validate_permissions_017.py` | `validate_permissions.py` |
| `validate_isolation_019.py` | `validate_isolation.py` |
| `validate_shutdown_020.py` | `validate_shutdown.py` |
| `validate_standalone_030.py` | `validate_standalone.py` |
| `validate_migration_030.py` (+ auxiliares do `_025`) | `validate_migration.py` |
| `test_vscode_launch_027.py` | `test_vscode_launch.py` |
| `validate_container_034.py` | `validate_container.py` |

## Ciclo das tarefas

`issue.py` automatiza o ciclo do Backlog.md descrito na skill `issue-first`:
`make issue.new`, `issue.start`, `issue.review`, `issue.accept` e `issue.merge`.
A integração só aceita tarefa Done com comentário de aceite, roda `make check` e
faz fast-forward no `main`, sem versão nem tag. `make release` reúne o que foi
integrado desde a última tag: roda `make check`, incrementa a versão com
`version.py` (`MINOR=1` abre a próxima linha 0.M), cria a seção da versão no
`CHANGELOG.md` e a tag. Se algo falhar, os dois desfazem tudo. `make release.push`
envia a versão e cria a página dela no GitHub, com o CHANGELOG, a lista de issues
e o link das diferenças. `DRY=1` simula qualquer um dos três.
Desde a ISSUE-276 o `backlog/` é só local: o registro da tarefa não é commitado, as worktrees o ligam ao checkout principal (`orca-setup.sh`) e a mensagem do commit de versão é `Release version X`, com a lista das issues no corpo.
`make issue.test` testa o fluxo em repositórios descartáveis, com um `gh` falso.

### Tarefas no GitHub Issues (ISSUE-277)

Uma tarefa ou é **local** (Backlog.md) ou está **no GitHub**; nunca nos dois. `backlog/github.json` é a chave: sem ele, ou com `ISSUE_GITHUB=0`, tudo continua local. A tarefa no GitHub é identificada pelo número da issue (`#N` nos commits, `<tipo>/N-slug` na branch, `ISSUE=N` no `make`); o mapa nesse arquivo só traduz os códigos `ISSUE-NNN` das tarefas anteriores a 22/12/2026. Arquivos de estudo, decisões e evidências continuam locais.

No GitHub uma tarefa está **aberta ou fechada**, sem PR, e um label acompanha: `open`, `in progress` (posto por `start`/`worktree`) ou `closed` (posto por `accept`). Fechar ou reabrir à mão no GitHub não troca o label. Fechar é decisão do usuário: fechada como *completed* é o aceite; como *not planned*, cancelada.

- `make issue.migrate [DIR=..] [APPLY=1]` move tarefas abertas que não estão em execução, a partir de arquivos em inglês (um por tarefa); simula por padrão, pode ser repetido e **apaga** a cópia local.
- `make issue.new` abre a tarefa só no GitHub (texto em inglês); `LOCAL=1` mantém local uma tarefa sensível.
- `start`, `worktree` e `review` comentam na issue (público, em inglês); `accept` comenta e fecha; `publish` exige a issue fechada como *completed* e comenta `Included in version X.`.
- Sem rede, uma tarefa que só existe no GitHub não pode ser lida; as locais seguem normalmente.
- O repositório é público: texto com caminho da máquina, `backlog/`, `.agents/`, e-mail ou `@nome` é recusado antes de qualquer escrita. Todo `gh` usa `-R` (o repositório é um fork).

## Referência de interface (ISSUE-065)

`make ui.reference OUT=/tmp/tunetrail-reference-new` exporta HTML/CSS/JS e assets de handlers reais com SQLite em memória e dados fictícios. O diretório deve ser novo; uma referência existente nunca é sobrescrita. Não lê `.env`, bancos ou sessões operacionais. O relógio das páginas públicas é fixo; a fixture agrega o interesse num intervalo fixo mantendo sua contagem real. Tokens CSRF/submissão/planos são mascarados só nos respectivos campos. A fixture da prévia usa os templates reais e células de calendário fixadas em 01/06/2024, sem alterar o relógio do runtime.

`make ui.compare BASE=/tmp/base NEW=/tmp/nova` compara os bytes exportados: saída 0 = idênticos; 1 = só indentação entre tags diferente (não é aceite visual); 2 = diferença de conteúdo ou arquivo ausente/extra. Espaços inline, CSS e ordem das regras são preservados na comparação. Metadados de rota também participam. A suíte `python3 -m unittest discover -s scripts -p test_compare_ui_reference.py` verifica o comparador.

Para capturar a referência exportada: `PLAYWRIGHT_MODULE=/caminho/node_modules/playwright node scripts/capture_ui_base.cjs /tmp/base /tmp/capturas`. Usa Chrome headless instalado (`CHROME_PATH` pode indicar outro Chromium), servidor efêmero em loopback, dados fictícios, seis larguras e dois temas. Não abre a instalação operacional. Requisições de fontes ao Google permanecem permitidas porque fazem parte do runtime atual; falhas são registradas. O manifesto inclui overflow e fontes efetivamente renderizadas via CDP, além dos estilos computados da retrospectiva em três larguras. Não confundir fallback por falha externa com o alvo de fontes locais da 070. As bandeiras vendorizadas não são duplicadas na referência: `flag-icons.sha256.json` registra os hashes de todos os SVG e da licença, comparados pela mesma verificação de bytes. Para capturar bandeiras, sirva `/web-assets/flag-icons/` diretamente de `assets/public/flag-icons/` no servidor temporário, sem copiar o pacote para a referência. Capturas não são teste automático de igualdade de pixels entre versões de navegador.

Para provar que uma reorganização do CSS manteve a cascata (ISSUE-068): `PLAYWRIGHT_MODULE=/caminho/node_modules/playwright node scripts/compare_computed_styles.cjs /tmp/base /tmp/nova /tmp/relatorio.json`, com duas referências exportadas por `make ui.reference`. Compara os estilos computados de todos os elementos (e de `::before`/`::after`) nas onze páginas, dois temas e cinco larguras, com fontes externas bloqueadas. Saída 0 = nenhuma diferença. Estados como hover, foco e diálogos abertos não são exercitados.

O `ui.css` servido é a concatenação, na ordem do `assets/manifest.json`, das partes em `assets/css/ui/` (`reset`, `tokens`, `base`, `layout/`, `components/`, `pages/`, `utilities`), cada uma dentro da sua `@layer`; a ordem das camadas é declarada no início de `reset.css`. O `admin.css` fica em `assets/css/admin/` na camada `pages`, salvo o `:focus-visible` genérico, mantido na `base` para continuar perdendo por especificidade para o foco do `ui.css`. Um `url()` dentro de uma parte é resolvido a partir do arquivo servido (`ui.css`, na raiz dos assets públicos), não da pasta da parte: escreva `url(fonts/x.woff2)` ou `url(/web-assets/fonts/x.woff2)`; um caminho que saia da raiz falha ao carregar os assets. Uma regra que precisa competir por especificidade com outra deve ficar na mesma camada que ela. `check_web_style.py` limita cada parte a 400 linhas.

## Distribuição externa (ISSUE-066)

`validate_web_distribution.py --binary ./tunetrail` integra a jornada `web-assets` de `make e2e`. Copia binário/assets/langs para diretório descartável, inicia via symlink com cwd `/`, verifica snapshot, headers e rotas protegidas e recusa raízes inválidas/binário sem assets antes de tocar no diretório de dados. As demais jornadas recebem os caminhos do checkout explicitamente; os nomes legados de configuração continuam sendo testados.

`make ui.reference.check` compara a renderização atual com os 113 arquivos de referência da ISSUE-106, com URLs versionadas e representações finais e faz parte de `make ui.check`/CI. O relógio e a versão da fixture ficam fixos em 2024/0.10 para que publicações futuras não invalidem a base apenas pelo número de versão. Somente tokens conhecidos são mascarados; mudanças reais de HTML/CSS continuam falhando.

A formatação dos templates na ISSUE-066 tem uma base complementar somente de HTML em `backlog/evidencias/issue-066/html-formatado/`. O gate daquela etapa usava `compare_ui_reference.py --html-baseline` para compará-la byte a byte e verificava os demais arquivos contra a base original da ISSUE-065.

`validate_web_cache.py` / `.cjs` verificam cache e histórico em sessões descartáveis dos navegadores reais (`make web.cache.check`). O Firefox usa WebDriver BiDi nativo; o proxy HTTPS confia apenas na chave do certificado efêmero dentro do perfil temporário do Chrome. O proxy registra o tráfego dos assets sem cookies/senhas. Requisitos e opções estão em DEVELOPMENT.md. O gate atual usa a referência completa da 106; o overlay da 066 permanece como evidência histórica.
