---
name: issue-first
description: Porta de entrada de qualquer mudança no TuneTrail. Consulte no INÍCIO do trabalho. Mudança funcional — correção de bug, funcionalidade, mudança de comportamento/UX, refatoração que não se prova neutra — exige uma issue no GitHub (#N) ANTES do código, uma branch com o número da tarefa, aceite do usuário (status Done) e integração na main com `make issue.merge`; a versão sai depois, com `make release`. Só mudanças que não alteram o comportamento em runtime (formatação, lint, comentários, testes, docs) dispensam a tarefa. Na dúvida, trate como funcional.
---

# Issue-first: registre antes de corrigir

Toda mudança substancial começa como uma issue no GitHub. A tarefa é identificada pelo número da issue, `#N` (decisão do usuário em 22/12/2026); o código `ISSUE-NNN` ficou só no histórico até a ISSUE-403. As mensagens de commit são em inglês, com o prefixo `#N: `. O `backlog/` é só local (ignorado pelo Git) e guarda estudos, decisões e evidências.
Ela é o registro durável de *o que estava errado ou era desejado*, *por quê* e
*como foi resolvido*, independente da mensagem de commit. Desde a ISSUE-277 a tarefa
nasce **no GitHub Issues** (texto em inglês, repositório público); não se criam mais
tarefas locais (sem `LOCAL=1`). As anteriores à 277 ainda em andamento seguem no
Backlog.md até o aceite; nunca nos dois. Push e PR continuam dependendo de autorização explícita.

Os comandos `make issue.*` (em `scripts/issue.py`) automatizam as etapas
mecânicas. Use-os; eles recusam atalhos que quebram o ciclo.

## As duas trilhas

Uma pergunta decide: *isto pode alterar o que o TuneTrail faz em runtime, ou
causar regressão?*

**Funcional — trilha completa (tarefa → branch → aceite → integração):**
- Correções de bug (qualquer comportamento que um usuário poderia encontrar).
- Funcionalidades novas.
- Mudanças perceptíveis: um padrão, um fluxo, um texto, uma opção de configuração,
  implantação.
- Refatorações que você não consegue afirmar com segurança que preservam o
  comportamento.

**Não funcional — sem tarefa:**
- Formatação, `gofmt`, `go vet`, correções de lint.
- Comentários, typos, documentação.
- Testes que não mudam o código principal.

Na trilha funcional as peças andam juntas: **sem tarefa ⇒ sem branch; tarefa ⇒
branch + integração.** Nunca meio-termo. Se não souber em qual trilha está, pergunte
ao usuário.

## Ciclo da tarefa

`Aberta → Planejada → Em andamento → (Aguardando aceite) → Done → integrada → lançada`

Aguardando aceite é opcional: o usuário pode aceitar direto de Em andamento.

| Etapa | Comando | O que faz |
| --- | --- | --- |
| Registrar | `make issue.new T="Title" TYPE=bug L=ui D="..."` | Abre a issue `Title` no GitHub (sem cópia local); o número dela é o identificador |
| Iniciar | `make issue.start ISSUE=60` | Cria/abre a branch `<tipo>/60-<slug>` a partir do `main`, marca Em andamento e comenta |
| Enviar para aceite (opcional) | `make issue.review ISSUE=60 MSG="Verificação: ..."` | Roda `make check`; se verde, marca Aguardando aceite com o comentário. **Avise o usuário** |
| Aceite | *usuário* | Só o usuário aprova. Depois registre: `make issue.accept ISSUE=60 MSG="approved by the user on DD/MM/YYYY"` (no GitHub comenta e fecha a issue como *completed*; em tarefa local marca Done com o comentário `Aceite:`). No GitHub há aberta ou fechada, com label `open`, `in progress` ou `closed`, e fechar é decisão do usuário |
| Integrar | `make issue.merge ISSUE=60` (`DRY=1` para simular) | Leva à `main`, sem versão; ver abaixo |
| Lançar | `make release` (`MINOR=1` para 0.M+1.0, `DRY=1` para simular) | Uma versão com tudo o que foi integrado |
| Enviar | `make release.push` | `main`, tag, imagem pública e página no GitHub; exige autorização |

`ISSUE` é o número da issue no GitHub: `60` ou `#60`. Uma issue aberta antes da mudança também aceita o código antigo (`ISSUE-396`).

### 1. Confirmar o problema
Para um bug, reproduza-o ou localize a causa no código antes de registrar. Uma boa
tarefa nomeia a causa, não só o sintoma.

### 2. Procurar antes de criar
`gh issue list -R ebrgr/tunetrail --search "<termos>"` para as do GitHub e `backlog search "<termos>" --plain` / `backlog task list --exclude-status Done --plain` para as locais.
Prefira comentar ou estender uma tarefa existente a duplicá-la.

### 3. Registrar
Use `make issue.new`, com **título, descrição e comentários em inglês** e sem caminhos da máquina, `backlog/`, e-mail, `@nome` ou trechos de conversa (o comando recusa). Tarefa local já existente segue a convenção `NNN — Título`,
`--type` (`bug`, `feature`, `enhancement`, `chore`, `docs`, `spike`), labels de
`backlog/config.yml` (não invente labels novas sem atualizar a configuração) e
critérios de aceite com `--ac`.

### 4. Iniciar e trabalhar na branch
`make issue.start ISSUE=N`. A branch carrega o número: `fix/60-paginacao`,
`feat/61-tags`. Nunca faça trabalho funcional direto no `main`.

**Todo commit da branch começa com `#N: `** no título, por exemplo
`#60: Fix the history pagination`. Use `git commit -m`: no editor do git uma linha
que começa com `#` é comentário (`make issue.start` troca esse caractere para `;`
neste repositório). A integração recusa a branch se algum
commit não tiver o prefixo — corrija com `git commit --amend` (último commit) ou
`git rebase -i main` (feito pelo usuário; agentes não usam modo interativo).

Antes de cada commit: revise o diff com a skill `deslop`, comente as funções
alteradas em inglês (ver `AGENTS.md`) e, se a mudança for visível ao usuário,
adicione a linha no `CHANGELOG.md` em `## [Unreleased]` no mesmo commit (skill
`changelog`).

### 5. Enviar para aceite (opcional, mas sempre avisado)
`make issue.review ISSUE=N MSG="Verificação: ..."`. O comentário diz o que foi
verificado e como. Marque com `--check-ac N` apenas critérios realmente
verificados. Registre evidências com `--add-ref backlog/evidencias/...`.

A etapa não é obrigatória: o usuário pode aceitar uma tarefa ainda Em andamento.
Mas **sempre que um agente (Claude, Codex ou outro) colocar uma tarefa em
Aguardando aceite, ele deve avisar o usuário na própria resposta**, com:

- o ID e o título da tarefa (`#61 — ...`);
- o que foi verificado (o mesmo conteúdo do comentário);
- o que falta para integrar: o aceite do usuário.

Uma tarefa não pode ficar em Aguardando aceite sem que o usuário saiba.

### 6. Aceite
**Done só com aceite explícito do usuário**, registrado em comentário que contenha
uma linha iniciada por `Aceite`. A integração verifica os dois. Chegar a Aguardando
aceite não é aceite; testes verdes não são aceite.

### 7. Integrar
`make issue.merge ISSUE=N` exige árvore limpa, tarefa Done com comentário de aceite e
exatamente uma branch `*/N-*`, e roda no checkout que está com a `main`. Ele faz rebase da
branch sobre a `main` local, roda `make check`, faz `merge --ff-only` e apaga a worktree e a
branch local. Não cria versão nem tag: a linha do CHANGELOG fica em `[Unreleased]`.

Se o rebase der conflito ou o check falhar, tudo volta ao estado anterior. Resolva na branch
da tarefa e repita.

### 8. Lançar uma versão
**Quem decide quando lançar é o usuário.** `make release` exige a `main` limpa e reúne todas
as tarefas integradas desde a última tag:

1. recusa se alguma delas não estiver aceita (reaberta, por exemplo);
2. roda `make check`;
3. incrementa a versão e transforma `[Unreleased]` na seção da versão;
4. cria o commit `Release version X`, com a lista das issues, e a tag anotada local;
5. comenta a versão em cada issue.

- `make release`: correções, 0.2.0 → 0.2.1. `MINOR=1`: conjunto de novidades, 0.1.19 → 0.2.0.
  Pergunte ao usuário qual, se ele não disser.
- Use `DRY=1` primeiro: mostra as tarefas e as notas sem alterar nada.
- Correção urgente ou de segurança: integre e lance na hora, com os mesmos dois comandos. A
  versão leva junto o que já estava integrado; avise o usuário do que mais vai sair.

### 9. Enviar
`make release.push` envia a `main` até a última versão, só a tag dela e cria a página da versão
no GitHub. A página traz a introdução e as entradas do CHANGELOG por tipo, a lista de todas as
issues da versão, o comando da imagem Docker e o link com todas as diferenças. `DRY=1` mostra o
texto completo sem enviar. O que foi integrado depois da versão continua local.
**Só com autorização do usuário para aquela versão:** a aprovação de um envio anterior não
vale para o próximo.

**O que ele dispara:** a tag aciona `.github/workflows/docker.yml`, que roda os testes e, se
passarem, publica a imagem no GHCR com a tag da versão **e como `latest`**. Diga isso ao
usuário ao pedir a autorização.

## Bug em trabalho não publicado: reabra a tarefa

Se o bug existe **só em código ainda não publicado** e há uma tarefa diretamente
relacionada (a que introduziu o defeito ou cujo comportamento ele quebra), volte
essa tarefa para `Em andamento` com um comentário (sintoma, causa, correção) em vez
de criar outra. Bug em versão já publicada sempre ganha tarefa própria e entrada
no `CHANGELOG.md`.

## Referências entre commits e tarefas

- `#60: ...` no título — o commit pertence à tarefa (obrigatório na branch).
- Para citar outra tarefa no corpo, use `Ref #55` ou `Part of #33`.
- O fechamento não depende de palavra-chave no commit: quem fecha é o aceite
  (Done), quem leva à `main` é `make issue.merge` e quem cria a versão é `make release`.

## O que uma boa tarefa contém

Para um **bug**:
- **Sintoma** — o que o usuário observou (com passos de reprodução).
- **Causa** — o defeito no código, quando conhecido (`arquivo:linha`).
- **Correção** — uma ou duas linhas sobre a mudança pretendida.
- **Desde** — **publicado** (existe na última tag, `git describe --tags --abbrev=0`)
  ou **não publicado** (só no trabalho depois dela). Um `git show <tag>:<arquivo>`
  ou `git grep <padrão> <tag>` resolve; não procure *qual* versão introduziu o bug.
  A resposta decide se o `CHANGELOG.md` ganha entrada (skill `changelog`).

Para **funcionalidade/mudança**: motivação e comportamento desejado, com critérios
de aceite verificáveis.

Escreva a descrição em parágrafos sem quebra de linha fixa. Ligue documentos com
`--add-doc doc-NNN`, dependências com `--depends-on ISSUE-NNN` e evidências com
`--add-ref`.

## Tarefas grandes: subtarefas, não checklists

Uma tarefa-mãe acompanha as filhas por `backlog task create ... -p ISSUE-NNN`
(subtarefas) e por milestones (`-m m-N`), que o Backlog.md contabiliza sozinho.
Não mantenha `- [ ]` manuais na descrição para acompanhar outras tarefas: ficam
desatualizados. Ideias ainda sem tarefa vão como lista simples, sem caixas.

## Por que existe

Mensagens de commit se perdem; tarefas são pesquisáveis, ligáveis e guardam
achados, causa raiz e motivação — o registro que você vai querer quando uma
regressão aparecer meses depois. Cada versão lista as tarefas
aceitas que contém, no commit, na tag e no CHANGELOG.
