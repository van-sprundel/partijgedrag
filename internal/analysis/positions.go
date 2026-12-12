package analysis

// Group by motion and party. A majority of members gives a party one
// position. Ties are excluded. Keep the filter aligned with votes_position_idx.
const validPartyVote = `v.source_deleted = false AND v.mistake = false
 AND v.party_source_id IS NOT NULL AND v.vote_type IN ('Voor', 'Tegen')`

const voteBalance = `SUM(CASE WHEN v.vote_type = 'Voor' THEN 1 ELSE -1 END)`
const partyPosition = `CASE WHEN ` + voteBalance + ` > 0 THEN 'FOR' ELSE 'AGAINST' END`
const clearPosition = ` HAVING ` + voteBalance + ` <> 0`

const compassPositions = `
 SELECT v.party_source_id,
        COALESCE(MAX(p.short_name), MAX(v.party_name), MAX(v.actor_name), v.party_source_id) AS party_name,
        ` + partyPosition + ` AS position
 FROM votes v
 LEFT JOIN parties p ON p.source_key = v.source_key AND p.source_id = v.party_source_id
 WHERE v.motion_key = m.motion_key AND ` + validPartyVote + `
   AND p.appointed IS NOT TRUE
 GROUP BY v.party_source_id` + clearPosition
