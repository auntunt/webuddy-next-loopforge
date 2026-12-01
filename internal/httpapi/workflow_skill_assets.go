package httpapi

import (
	"path/filepath"
	"sort"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

type workflowSkillAssetFile struct {
	SkillID    string `json:"skillId"`
	SkillName  string `json:"skillName"`
	Path       string `json:"path"`
	Kind       string `json:"kind"` // script | playbook | reference | skill
	Executable bool   `json:"executable"`
	SizeBytes  int    `json:"sizeBytes"`
	Content    string `json:"content"`
}

func classifySkillAssetFile(path, content string) (kind string, executable bool) {
	slash := filepath.ToSlash(filepath.Clean(path))
	switch {
	case strings.HasPrefix(slash, "scripts/") || strings.HasSuffix(slash, ".sh") || strings.HasPrefix(content, "#!"):
		return "script", true
	case strings.HasPrefix(slash, "playbooks/"):
		return "playbook", false
	case strings.HasPrefix(slash, "references/") || strings.HasPrefix(slash, "templates/"):
		return "reference", false
	default:
		return "skill", false
	}
}

// collectWorkflowSkillAssets gathers every Skill bundle (SKILL.md + executable
// scripts + references/playbooks) attached to a workflow or its node agents.
func collectWorkflowSkillAssets(store *repo.Store, wf domain.WorkflowDefinition) []workflowSkillAssetFile {
	if store == nil {
		return nil
	}
	seenSkill := map[string]bool{}
	skills := make([]domain.SkillDefinition, 0)
	addSkill := func(sk domain.SkillDefinition) {
		if sk.ID == "" || seenSkill[sk.ID] {
			return
		}
		seenSkill[sk.ID] = true
		skills = append(skills, sk)
	}

	// 1. Skills embedded in GenericTemplate (or fallback embedded pstack bundle)
	if tpl, ok := store.GenericTemplateByWorkflow(wf.ID); ok {
		for _, sk := range tpl.Skills {
			addSkill(sk)
		}
	}
	if len(skills) == 0 {
		for _, sk := range repo.PstackSkillBundleForWorkflow(wf.ID, time.Time{}) {
			addSkill(sk)
		}
	}
	// Also support project-cloned copies tagged with generic-source:<id>
	if len(skills) == 0 {
		for _, tag := range wf.Tags {
			if strings.HasPrefix(tag, "generic-source:") {
				srcID := strings.TrimPrefix(tag, "generic-source:")
				for _, sk := range repo.PstackSkillBundleForWorkflow(srcID, time.Time{}) {
					addSkill(sk)
				}
			}
		}
	}

	// 2. Project/catalog Skills explicitly attached to workflow node agents
	agentByID := map[string]domain.AgentDefinition{}
	for _, a := range store.Agents() {
		agentByID[a.ID] = a
	}
	skillByID := map[string]domain.SkillDefinition{}
	for _, sk := range store.Skills() {
		skillByID[sk.ID] = sk
	}
	for _, n := range wf.Nodes {
		ag, ok := agentByID[n.AgentID]
		if !ok {
			continue
		}
		for _, sid := range ag.Skills {
			if sk, exists := skillByID[sid]; exists {
				addSkill(sk)
			}
		}
	}

	out := make([]workflowSkillAssetFile, 0)
	for _, sk := range skills {
		if strings.TrimSpace(sk.Content) != "" {
			out = append(out, workflowSkillAssetFile{
				SkillID:    sk.ID,
				SkillName:  sk.Name,
				Path:       "SKILL.md",
				Kind:       "skill",
				Executable: false,
				SizeBytes:  len(sk.Content),
				Content:    sk.Content,
			})
		}
		paths := make([]string, 0, len(sk.Files))
		for p := range sk.Files {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		for _, p := range paths {
			body := sk.Files[p]
			kind, exec := classifySkillAssetFile(p, body)
			out = append(out, workflowSkillAssetFile{
				SkillID:    sk.ID,
				SkillName:  sk.Name,
				Path:       filepath.ToSlash(p),
				Kind:       kind,
				Executable: exec,
				SizeBytes:  len(body),
				Content:    body,
			})
		}
		// Include binary skill_files if stored in catalog
		if bin := store.SkillFileContents(sk.ID); len(bin) > 0 {
			bPaths := make([]string, 0, len(bin))
			for p := range bin {
				if _, dup := sk.Files[p]; !dup {
					bPaths = append(bPaths, p)
				}
			}
			sort.Strings(bPaths)
			for _, p := range bPaths {
				body := string(bin[p])
				kind, exec := classifySkillAssetFile(p, body)
				out = append(out, workflowSkillAssetFile{
					SkillID:    sk.ID,
					SkillName:  sk.Name,
					Path:       filepath.ToSlash(p),
					Kind:       kind,
					Executable: exec,
					SizeBytes:  len(bin[p]),
					Content:    body,
				})
			}
		}
	}
	return out
}
