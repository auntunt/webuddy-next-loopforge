// Deterministic, offline-capable natural-language parser for homepage
// "交给同事" work-request handoffs. Zero hardcoded names, projects, files, or IDs.

function trimStr(v) {
  return String(v || "").trim();
}

function escapeRegExp(s) {
  return String(s).replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function userDisplayName(u) {
  if (!u) return "";
  return trimStr(u.chineseName || u.name || u.displayName || u.loginName || "");
}

function userAliases(u) {
  const out = [];
  const add = (v) => {
    const s = trimStr(v);
    if (s && s.length >= 2 && !out.includes(s)) out.push(s);
  };
  add(u?.chineseName);
  add(u?.name);
  add(u?.displayName);
  add(u?.loginName);
  return out;
}

export function getProjectMemberUsers(project, users = []) {
  const byId = new Map();
  for (const u of users || []) {
    if (u && Number(u.id) > 0) byId.set(Number(u.id), u);
  }
  if (!project) return [...byId.values()];
  const ids = new Set();
  if (Number(project.ownerId) > 0) ids.add(Number(project.ownerId));
  for (const m of project.members || []) {
    const uid = Number(m?.userId || m?.id || 0);
    if (uid > 0) ids.add(uid);
  }
  if (ids.size === 0) return [...byId.values()];
  const out = [];
  for (const uid of ids) {
    const u = byId.get(uid);
    if (u) {
      out.push(u);
    } else {
      const m = (project.members || []).find((x) => Number(x?.userId || x?.id) === uid);
      if (m) {
        out.push({
          id: uid,
          loginName: m.loginName || m.name || "",
          chineseName: m.chineseName || m.name || "",
          role: m.role || "member",
        });
      }
    }
  }
  return out;
}

export function getProjectWriterUsers(project, users = []) {
  const members = getProjectMemberUsers(project, users);
  if (!project || !Array.isArray(project.members) || project.members.length === 0) {
    return members;
  }
  const roleById = new Map();
  for (const m of project.members) {
    roleById.set(Number(m?.userId || m?.id || 0), String(m?.role || "").toLowerCase());
  }
  return members.filter((u) => {
    const uid = Number(u.id);
    if (uid === Number(project.ownerId)) return true;
    return roleById.get(uid) !== "viewer";
  });
}

function matchUsersByAlias(text, candidateUsers) {
  // Build unique alias -> matching user list (so duplicate names are detected!).
  const aliasMap = new Map();
  for (const u of candidateUsers || []) {
    for (const alias of userAliases(u)) {
      const key = alias.toLowerCase();
      if (!aliasMap.has(key)) aliasMap.set(key, { alias, users: [] });
      const entry = aliasMap.get(key);
      if (!entry.users.some((x) => Number(x.id) === Number(u.id))) {
        entry.users.push(u);
      }
    }
  }
  // Sort aliases longest-first so "林溪明" matches before "林溪".
  const aliases = [...aliasMap.values()].sort((a, b) => b.alias.length - a.alias.length);
  const mentions = [];
  for (const entry of aliases) {
    const isAscii = /^[A-Za-z0-9_.-]+$/.test(entry.alias);
    const re = isAscii
      ? new RegExp(`(?<![A-Za-z0-9_])${escapeRegExp(entry.alias)}(?![A-Za-z0-9_])`, "gi")
      : new RegExp(escapeRegExp(entry.alias), "gi");
    let m;
    while ((m = re.exec(text)) !== null) {
      const start = m.index;
      const end = start + m[0].length;
      const overlaps = mentions.some((x) => !(end <= x.start || start >= x.end));
      if (!overlaps) {
        mentions.push({
          alias: entry.alias,
          matched: m[0],
          start,
          end,
          users: entry.users,
        });
      }
    }
  }
  mentions.sort((a, b) => a.start - b.start);
  return mentions;
}

const ROLE_PREFIX_OPT = "(?:(?:技术|开发|研发|工程|运营|业务|财务|合规|风控|测试|产品|数据|后端|前端|设计)?(?:同事|同学|这边|老师)?)?";
const ASSIGNEE_BEFORE_RE = new RegExp(`(?:请|让|交给|交由|派给|指派给|由|找|麻烦|安排|叫)\\s*${ROLE_PREFIX_OPT}\\s*$`);
const ASSIGNEE_AFTER_RE = /^\s*(?:来|去|帮我|帮忙|协助|先|负责|这边){0,2}\s*(?:处理|做|导出|输出|生成|整理|负责|接手|完成|执行|开发|实现|汇总|拉取|准备|修复|排查|出|跟进|跑|写|筛选|过滤|提取)/;
const ASSIGNEE_ACTION_VERB_RE = /(?:做|导出|输出|生成|处理|整理|负责|接手|完成|执行|汇总|拉取|准备|修复|开发|实现|排查|筛选|过滤|提取|出)/;
const REVIEW_VERB_RE = /(?:复核|审核|核对|把关|审阅|查验|过目|评审)/;
const REVIEWER_BEFORE_RE = new RegExp(`(?:请|让|由|给|交给|交由|找|需要|发给)?\\s*${ROLE_PREFIX_OPT}\\s*$`);
const REVIEWER_AFTER_RE = /^\s*(?:来|去|先|再|帮我|帮忙|负责|进行|做|这边|一下|一次|一遍|一个|个){0,5}\s*(?:复核|审核|核对|把关|审阅|检查|看完|查验|过目|评审)/;
const SIGNER_AFTER_RE = /^\s*(?:来|去|最终|最后|负责|这边|确认){0,2}\s*(?:签收|验收|确认完成|最终确认|拍板|确认)/;
const SELF_SIGNER_RE = /(?:我|本人|我自己)(?:这边|来|去|最终|最后|负责|进行|确认|（[^）]{1,8}）|\([^)]{1,8}\)){0,3}(?:签收|验收|确认完成|最终确认|确认)/;
const QUESTION_OR_CHAT_RE = /(?:在吗|什么意思|怎么看|上次发|聊一下|问一下|帮我查|帮我看|代码怎么|是谁|为什么|能不能解释)/;

function classifyMentionRole(text, mention, nextMentionStart = text.length) {
  const before = text.slice(Math.max(0, mention.start - 16), mention.start);
  const clauseEnd = Math.min(text.length, nextMentionStart);
  const after = text.slice(mention.end, Math.min(clauseEnd, mention.end + 24));
  const immediateClause = after.split(/[，,。！？；;\n]/)[0] || "";

  if (
    (REVIEWER_AFTER_RE.test(after) || (immediateClause.length <= 16 && REVIEW_VERB_RE.test(immediateClause))) &&
    REVIEWER_BEFORE_RE.test(before)
  ) {
    return { role: "reviewer", strong: true };
  }
  if (SIGNER_AFTER_RE.test(after)) {
    // Disambiguate "苏宁看完实物并通过后由你确认" vs explicit "苏宁复核"
    if (/通过|核对|复核|审/.test(after.slice(0, 6))) {
      return { role: "reviewer", strong: true };
    }
    return { role: "signer", strong: true };
  }
  if (ASSIGNEE_AFTER_RE.test(after)) {
    return { role: "assignee", strong: true };
  }
  // Check clause-scoped wider window for adverbials like "林溪按最新数据导出..." / "请林溪把...导出来"
  const rawWider = text.slice(mention.end, Math.min(clauseEnd, mention.end + 36));
  const widerAfter = rawWider.split(/[。！？\n]/)[0] || "";
  if (REVIEWER_BEFORE_RE.test(before) && REVIEW_VERB_RE.test(widerAfter) && !/(?:导出|输出|生成|开发|实现|修复|排查)/.test(widerAfter.split(REVIEW_VERB_RE)[0] || "")) {
    return { role: "reviewer", strong: true };
  }
  if (ASSIGNEE_BEFORE_RE.test(before)) {
    // e.g. "交给林溪，导出一份表" or "请技术同事林溪按最新数据导出 result.csv"
    if (/(?:交给|交由|派给|指派给)/.test(before)) {
      return { role: "assignee", strong: true };
    }
    if (ASSIGNEE_ACTION_VERB_RE.test(widerAfter)) {
      return { role: "assignee", strong: true };
    }
  }
  if (/^\s*(?:帮我|帮忙|协助|来|去)\s*(?:把|按|根据|从|将|对|给)/.test(widerAfter) && ASSIGNEE_ACTION_VERB_RE.test(widerAfter)) {
    return { role: "assignee", strong: true };
  }
  return { role: "", strong: false };
}

export function deriveHandoffTitle(text, matchedProjectName = "", mentions = []) {
  const raw = trimStr(text);
  if (!raw) return "";
  const lines = raw.split(/\r?\n/).map((l) => l.trim()).filter(Boolean);
  if (lines.length > 1 && lines[0].length <= 42) {
    return lines[0];
  }
  // Strip leading locative project intro (e.g. "请在「零售运营」项目里，") before splitting clauses.
  let body = raw.split(/[。！？\n]/)[0]?.trim() || raw;
  if (matchedProjectName) {
    const pEsc = escapeRegExp(matchedProjectName);
    body = body
      .replace(new RegExp(`^(?:请|麻烦|帮忙)?(?:在|于|给|为|针对|关于)?[「《"'\\s]*${pEsc}[」》"'\\s]*(?:项目)?(?:里|中|内|下|的)?[，,、：:\\s]*`, "i"), "")
      .trim();
  }
  const clauses = body.split(/[，,；;]/).map((c) => c.trim()).filter(Boolean);
  const stripMentions = (s) => {
    let out = s;
    for (const m of mentions || []) {
      if (!m?.matched) continue;
      out = out.replace(
        new RegExp(`(?:请|让|交给|交由|派给|指派给|麻烦|安排|由)?\\s*${ROLE_PREFIX_OPT}\\s*${escapeRegExp(m.matched)}(?:来|去|给|帮我|帮忙|把)?(?:处理|负责|接手|复核|审核|核对|签收|验收|做)?`, "gi"),
        " ",
      );
    }
    return out.replace(/^(?:给|为|把|将|请|麻烦|帮忙|需要|要)\s*/, "").replace(/\s+/g, " ").trim();
  };
  let core = "";
  for (const cl of clauses) {
    const cleaned = stripMentions(cl);
    if (cleaned.length >= 2) {
      core = cleaned;
      break;
    }
  }
  if (core && core.length >= 2 && core.length <= 28) {
    if (!/^(?:导出|输出|生成|整理|修复|制作|准备|汇总|核对|更新|开发|实现|排查)/.test(core)) {
      const verbMatch = raw.match(/(导出|生成|整理|修复|制作|准备|汇总|更新|开发|实现|排查)/);
      if (verbMatch && !core.includes(verbMatch[1])) {
        const combined = `${verbMatch[1]}${core}`;
        if (combined.length <= 32) return combined;
      }
    }
    return core;
  }
  if (core.length > 28) {
    return `${core.slice(0, 26).trim()}…`;
  }
  const clean = (clauses[0] || body || raw).replace(/\s+/g, " ").trim();
  return clean.length > 40 ? `${clean.slice(0, 38).trim()}…` : clean;
}

/**
 * Parses natural-language input on the homepage into a structured collaboration
 * work-request draft. Never hardcodes names, projects, filenames, or orders.
 */
export function parseCollabHandoff({
  text = "",
  projects = [],
  users = [],
  currentUser = null,
  activeProjectId = "",
  forceMode = false,
} = {}) {
  const raw = trimStr(text);
  const activeProjects = (projects || []).filter((p) => p && !p.archivedAt);
  const emptyResult = {
    isHandoff: false,
    explicitSignal: false,
    projectId: "",
    projectName: "",
    projectMatchedFromText: false,
    projectAmbiguous: [],
    assigneeUserId: 0,
    assigneeName: "",
    reviewerUserId: 0,
    reviewerName: "",
    signerUserId: Number(currentUser?.id || 0),
    signerName: userDisplayName(currentUser),
    title: "",
    description: raw,
    ambiguities: {},
    needsClarification: [],
  };
  if (!raw) return emptyResult;

  // 1. Match project from text (longest name/key first; detect duplicate project names).
  let matchedProject = null;
  let projectMatchedFromText = false;
  const projectMatches = [];
  const sortedProjects = [...activeProjects].sort((a, b) => trimStr(b.name).length - trimStr(a.name).length);
  for (const p of sortedProjects) {
    const pName = trimStr(p.name);
    const pKey = trimStr(p.key);
    let hit = false;
    if (pName && pName.length >= 2 && raw.toLowerCase().includes(pName.toLowerCase())) {
      hit = true;
    } else if (pKey && pKey.length >= 2) {
      const keyRe = new RegExp(`(?<![A-Za-z0-9_])${escapeRegExp(pKey)}(?![A-Za-z0-9_])`, "i");
      if (keyRe.test(raw)) hit = true;
    }
    if (hit) projectMatches.push(p);
  }
  const projectAmbiguous = [];
  if (projectMatches.length === 1) {
    matchedProject = projectMatches[0];
    projectMatchedFromText = true;
  } else if (projectMatches.length > 1) {
    // Check if the top matches have the same name (true ambiguity) vs substring overlap.
    const topLen = trimStr(projectMatches[0].name).length;
    const tied = projectMatches.filter((p) => trimStr(p.name).length === topLen);
    if (tied.length === 1) {
      matchedProject = tied[0];
      projectMatchedFromText = true;
    } else {
      projectAmbiguous.push(...tied);
    }
  }
  if (!matchedProject && projectAmbiguous.length === 0) {
    if (activeProjectId) {
      matchedProject = activeProjects.find((p) => p.id === activeProjectId) || null;
    } else if (activeProjects.length === 1) {
      matchedProject = activeProjects[0];
    }
  }

  // 2. Build candidate user pool (scoped to matched project when known, else all visible users).
  const candidateUsers = matchedProject
    ? getProjectMemberUsers(matchedProject, users)
    : (users || []).filter((u) => u && Number(u.id) > 0);
  const mentions = matchUsersByAlias(raw, candidateUsers);

  const roleHits = { assignee: null, reviewer: null, signer: null };
  const ambiguities = {};
  let strongSignals = 0;

  for (let i = 0; i < mentions.length; i++) {
    const m = mentions[i];
    const nextStart = i + 1 < mentions.length ? mentions[i + 1].start : raw.length;
    const { role, strong } = classifyMentionRole(raw, m, nextStart);
    if (!role || !strong) continue;
    strongSignals++;
    if (roleHits[role]) continue;
    // Exclude current user as self-assignee if multiple matches exist? No, keep honest disambiguation.
    if (m.users.length > 1) {
      ambiguities[role] = {
        alias: m.alias,
        candidates: m.users.map((u) => ({
          id: Number(u.id),
          name: userDisplayName(u),
          loginName: trimStr(u.loginName),
        })),
        prompt:
          role === "assignee"
            ? `有 ${m.users.length} 位「${m.alias}」，交给哪位处理？`
            : role === "reviewer"
              ? `有 ${m.users.length} 位「${m.alias}」，请哪位复核？`
              : `有 ${m.users.length} 位「${m.alias}」，由哪位签收？`,
      };
      roleHits[role] = { ambiguous: true, alias: m.alias };
    } else if (m.users.length === 1) {
      const u = m.users[0];
      roleHits[role] = { id: Number(u.id), name: userDisplayName(u) };
    }
  }

  const hasSelfSigner = SELF_SIGNER_RE.test(raw);
  if (hasSelfSigner) strongSignals++;

  // Guard against ordinary chat: require clear handoff cues unless forceMode is enabled.
  const looksLikeCasualChat = QUESTION_OR_CHAT_RE.test(raw) && !roleHits.assignee && !roleHits.reviewer;
  const hasAssigneeOrReviewer = Boolean(roleHits.assignee || roleHits.reviewer);
  const isHandoff = forceMode || (!looksLikeCasualChat && hasAssigneeOrReviewer && strongSignals >= 1);

  if (!isHandoff) {
    return emptyResult;
  }

  // Signer defaults to authenticated current user unless explicitly assigned to someone else.
  let signerUserId = Number(currentUser?.id || 0);
  let signerName = userDisplayName(currentUser);
  if (roleHits.signer && !roleHits.signer.ambiguous && roleHits.signer.id > 0 && !hasSelfSigner) {
    signerUserId = roleHits.signer.id;
    signerName = roleHits.signer.name;
  }

  const assigneeUserId = roleHits.assignee && !roleHits.assignee.ambiguous ? roleHits.assignee.id : 0;
  const assigneeName = roleHits.assignee && !roleHits.assignee.ambiguous ? roleHits.assignee.name : "";
  const reviewerUserId = roleHits.reviewer && !roleHits.reviewer.ambiguous ? roleHits.reviewer.id : 0;
  const reviewerName = roleHits.reviewer && !roleHits.reviewer.ambiguous ? roleHits.reviewer.name : "";

  const needsClarification = [];
  if (projectAmbiguous.length > 1) {
    needsClarification.push(`匹配到多个项目（${projectAmbiguous.map((p) => p.name).join("、")}），请选择一个`);
  } else if (!matchedProject && activeProjects.length > 0) {
    needsClarification.push("请选择任务所属项目");
  }
  for (const key of ["assignee", "reviewer", "signer"]) {
    if (ambiguities[key]?.prompt) needsClarification.push(ambiguities[key].prompt);
  }

  const title = deriveHandoffTitle(raw, matchedProject?.name || "", mentions);

  return {
    isHandoff: true,
    explicitSignal: hasAssigneeOrReviewer,
    projectId: matchedProject?.id || "",
    projectName: matchedProject?.name || "",
    projectMatchedFromText,
    projectAmbiguous,
    assigneeUserId,
    assigneeName,
    reviewerUserId,
    reviewerName,
    signerUserId,
    signerName,
    title,
    description: raw,
    ambiguities,
    needsClarification,
  };
}
