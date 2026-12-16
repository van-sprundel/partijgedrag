INSERT INTO parties(party_key,source_key,jurisdiction_key,source_id,short_name,active_from)
SELECT id,'tweedekamer-odata-v2','nl-tweede-kamer',id,id,'2020-01-01'
FROM unnest(ARRAY['D66','VVD','CDA']) id;

INSERT INTO motions(motion_key,source_key,jurisdiction_key,source_id,number,title,subject,status,
                    proposed_at,votes_synced_at,bullet_points,document_url)
SELECT id,'tweedekamer-odata-v2','nl-tweede-kamer',id,id,'Landbouw- en Visserijraad',
       'Motie van het lid De Vries over bescherming van de Zeeuwse oestersector','Vrijgegeven',
       day::timestamptz,now(),'["verzoekt de regering om de kweekpercelen te beschermen"]',
       CASE WHEN id='split' THEN 'https://zoek.officielebekendmakingen.nl/kst-21501-32-1866.xml' END
FROM (VALUES ('old','2026-02-22 22:59Z'), ('split','2026-02-22 23:00Z'),
             ('tied','2026-03-01 23:00Z'), ('same','2026-06-30 22:00Z')) AS m(id,day);

INSERT INTO jurisdictions(jurisdiction_key,kind,name) VALUES ('nl-provincie-limburg','province','Limburg');
INSERT INTO data_sources(source_key,jurisdiction_key,provider,name,base_url)
VALUES ('limburg','nl-provincie-limburg','obv','Limburg','https://example.org');
INSERT INTO motions(motion_key,source_key,jurisdiction_key,source_id,number,title,kind,proposed_at)
VALUES ('local','limburg','nl-provincie-limburg','local','3338','Wonen in Limburg','Motie','2026-07-01');
INSERT INTO motion_categories(motion_key,category_key) VALUES ('local','provincie-wonen'),('split','landbouw');

INSERT INTO decisions(decision_key,source_key,motion_key,source_id,decision_type)
SELECT motion_key,source_key,motion_key,motion_key,'Stemmen - aangenomen' FROM motions;
-- One member dissents on "same". On "tied" the CDA itself ties, leaving
-- two coalition parties with opposite positions. Corrections must not break ties.
INSERT INTO votes(vote_key,source_key,motion_key,decision_key,source_id,party_source_id,
                  party_name,vote_type,person_source_id,mistake,source_deleted)
SELECT id,'tweedekamer-odata-v2',motion,motion,id,party,party,vote,id,mistake,deleted
FROM (VALUES
 ('1','old','VVD','Voor',false,false), ('2','old','D66','Tegen',false,false),
 ('3','split','VVD','Tegen',false,false), ('4','split','D66','Voor',false,false),
 ('5','split','CDA','Voor',false,false), ('6','tied','D66','Voor',false,false),
 ('7','tied','VVD','Tegen',false,false), ('8','tied','CDA','Voor',false,false),
 ('9','tied','CDA','Tegen',false,false), ('10','tied','CDA','Tegen',true,false),
 ('11','tied','CDA','Voor',false,true), ('12','tied','CDA','Onthouden',false,false),
 ('13','same','D66','Voor',false,false), ('14','same','D66','Voor',false,false),
 ('15','same','D66','Tegen',false,false), ('16','same','VVD','Voor',false,false),
 ('17','same','CDA','Voor',false,false)
) AS v(id,motion,party,vote,mistake,deleted);

INSERT INTO parties(party_key,source_key,jurisdiction_key,source_id,short_name,active_from)
VALUES ('limburg:obv-1','limburg','nl-provincie-limburg','obv-1','PvdL','2020-01-01'),
       ('limburg:obv-2','limburg','nl-provincie-limburg','obv-2','GroenLinks Limburg','2020-01-01');
INSERT INTO votes(vote_key,source_key,motion_key,decision_key,source_id,party_source_id,
                  party_name,vote_type,party_size,mistake,source_deleted)
VALUES ('l1','limburg','local','local','l1','obv-1','Fractie PvdL','Voor',3,false,false),
       ('l2','limburg','local','local','l2','obv-2','Fractie GroenLinks Limburg','Voor',2,false,false);
