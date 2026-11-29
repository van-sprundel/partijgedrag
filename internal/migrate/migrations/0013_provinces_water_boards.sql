-- Provincies and waterschappen come from Open Besluitvorming like gemeenten.
ALTER TABLE jurisdictions DROP CONSTRAINT IF EXISTS jurisdictions_kind_check;
ALTER TABLE jurisdictions ADD CONSTRAINT jurisdictions_kind_check
  CHECK (kind IN ('country', 'municipality', 'province', 'water_board'));

-- Geborgde zetels in a waterschap are appointed, not elected: the stemwijzer
-- leaves them out of positions and results.
ALTER TABLE parties ADD COLUMN IF NOT EXISTS appointed boolean NOT NULL DEFAULT false;

-- A theme belongs to one jurisdiction (the Tweede Kamer) or to every
-- jurisdiction of a kind, so all twelve provincies share one set.
ALTER TABLE categories ALTER COLUMN jurisdiction_key DROP NOT NULL;
ALTER TABLE categories ADD COLUMN IF NOT EXISTS jurisdiction_kind text;
ALTER TABLE categories DROP CONSTRAINT IF EXISTS categories_scope_check;
ALTER TABLE categories ADD CONSTRAINT categories_scope_check
  CHECK ((jurisdiction_key IS NULL) <> (jurisdiction_kind IS NULL));
CREATE UNIQUE INDEX IF NOT EXISTS categories_kind_name_idx
  ON categories (jurisdiction_kind, name) WHERE jurisdiction_kind IS NOT NULL;

-- Keywords match whole words; a trailing * matches any word that starts with
-- it, for Dutch compounds ("dijk*" finds dijkversterking).
INSERT INTO categories (category_key, jurisdiction_kind, name, kind, keywords)
VALUES
  ('provincie-natuur', 'province', 'Natuur', 'generic', ARRAY['natuur', 'natuurgebied*', 'natuurbeheer*', 'natuurherstel', 'natuurinclusie*', 'natuurontwikkeling', 'natuurwaarden', 'biodiversiteit', 'natura 2000', 'natuurnetwerk*', 'nnn', 'bos', 'bossen', 'bomen', 'wolf', 'wolven', 'weidevogel*', 'landschap*', 'faunabeheer*', 'jacht', 'ganzen']),
  ('provincie-landbouw', 'province', 'Landbouw en stikstof', 'generic', ARRAY['landbouw*', 'boer', 'boeren', 'boerenbedrijv*', 'agrari*', 'veehouder*', 'melkvee*', 'mest*', 'stikstof*', 'gebiedsproces*', 'landelijk gebied', 'piekbelaster*', 'glastuinbouw']),
  ('provincie-energie', 'province', 'Energie en klimaat', 'generic', ARRAY['energie*', 'windmolen*', 'windturbine*', 'windpark*', 'zonnepark*', 'zonneweide*', 'zonnepanel*', 'zonne-energie', 'kernenergie', 'kerncentrale*', 'waterstof*', 'warmtenet*', 'netcongestie', 'stroomnet*', 'klimaat*', 'co2', 'uitstoot', 'verduurzam*', 'circulai*']),
  ('provincie-ov', 'province', 'Openbaar vervoer', 'generic', ARRAY['openbaar vervoer', 'ov', 'ov-concessie*', 'concessie*', 'bus', 'bussen', 'buslijn*', 'busverbinding*', 'bushalte*', 'trein*', 'spoor', 'spoorlijn*', 'spoorverbinding*', 'spoorweg*', 'stoptrein*', 'station*', 'tram*', 'sneltram*', 'doelgroepenvervoer', 'regiotaxi', 'arriva', 'qbuzz', 'keolis', 'connexxion']),
  ('provincie-wegen', 'province', 'Wegen en fiets', 'generic', ARRAY['provinciale weg*', 'wegennet', 'rondweg*', 'wegverbreding*', 'wegdek', 'n-weg*', 'rotonde*', 'kruispunt*', 'verkeersveiligheid', 'verkeer', 'verkeers*', 'fiets*', 'snelfietsroute*', 'brug', 'bruggen', 'vaarweg*', 'kanaal', 'sluis', 'sluizen', 'mobiliteitsplan*']),
  ('provincie-wonen', 'province', 'Wonen en ruimte', 'generic', ARRAY['woning*', 'wonen', 'huisvesting', 'bouwlocatie*', 'flexwon*', 'omgevingsvisie', 'omgevingsverordening', 'ruimtelijke ordening', 'bedrijventerrein*', 'distributiecentr*', 'verdozing', 'datacenter*', 'kleine kernen']),
  ('provincie-water', 'province', 'Water en bodem', 'generic', ARRAY['grondwater*', 'drinkwater*', 'waterkwaliteit', 'droogte', 'wateroverlast', 'overstroming*', 'dijk*', 'bodem*', 'bodemdaling', 'pfas', 'chemours', 'zwemwater*']),
  ('provincie-economie', 'province', 'Economie en werk', 'generic', ARRAY['economie', 'regionale economie', 'ondernemer*', 'mkb', 'werkgelegenheid', 'arbeidsmarkt*', 'innovatie*', 'toerisme', 'toeristisch*', 'recreatie*', 'luchthaven*', 'vliegveld*', 'airport', 'haven*', 'industrie*']),
  ('provincie-cultuur', 'province', 'Cultuur en erfgoed', 'generic', ARRAY['cultuur*', 'cultureel', 'culturele', 'erfgoed*', 'monument*', 'museum*', 'musea', 'kunst', 'kunsten', 'bibliothe*', 'streektaal', 'streektalen', 'friese taal', 'limburgse taal', 'sport', 'sporten', 'evenement*']),
  ('provincie-bestuur', 'province', 'Bestuur en financiën', 'generic', ARRAY['opcenten', 'motorrijtuigenbelasting', 'provinciefonds', 'lastenverzwaring', 'reserves', 'integriteit*', 'rekenkamer', 'herindeling*', 'interbestuurlijk*', 'participatie*', 'democrati*']),
  ('provincie-asiel', 'province', 'Asiel en opvang', 'generic', ARRAY['asiel*', 'azc', 'azc''s', 'spreidingswet', 'statushouder*', 'vluchteling*', 'migratie*', 'arbeidsmigrant*']),

  ('provincie-windmolens', 'province', 'Windmolens', 'hot_topic', ARRAY['windmolen*', 'windturbine*', 'windpark*', 'windenergie']),
  ('provincie-wolf', 'province', 'Wolf', 'hot_topic', ARRAY['wolf', 'wolven', 'wolvenaanval*', 'probleemwolf*']),
  ('provincie-stikstof', 'province', 'Stikstof', 'hot_topic', ARRAY['stikstof*', 'natura 2000', 'piekbelaster*', 'uitkoop*', 'opkoop*']),
  ('provincie-opcenten', 'province', 'Opcenten', 'hot_topic', ARRAY['opcenten', 'motorrijtuigenbelasting']),
  ('provincie-buslijnen', 'province', 'Buslijnen', 'hot_topic', ARRAY['buslijn*', 'busverbinding*', 'bushalte*', 'dienstregeling*', 'ov-concessie*', 'concessie*']),

  ('waterschap-veiligheid', 'water_board', 'Dijken en waterveiligheid', 'generic', ARRAY['dijk*', 'waterkering*', 'waterveiligheid', 'hoogwater*', 'overstroming*', 'kade', 'kades', 'kaden', 'stormvloed*', 'deltaprogramma', 'hwbp', 'hoogwaterbeschermingsprogramma']),
  ('waterschap-kwaliteit', 'water_board', 'Waterkwaliteit', 'generic', ARRAY['waterkwaliteit', 'krw', 'kaderrichtlijn water', 'vervuiling', 'verontreinig*', 'pfas', 'pfoa', 'genx', 'chemours', 'gewasbeschermingsmiddel*', 'bestrijdingsmiddel*', 'glyfosaat', 'medicijnresten', 'microplastic*', 'blauwalg*', 'zwemwater*']),
  ('waterschap-peil', 'water_board', 'Droogte en waterpeil', 'generic', ARRAY['droogte', 'verdroging', 'peil', 'peilen', 'peilbesluit*', 'waterpeil*', 'grondwater*', 'grondwaterpeil*', 'beregening*', 'onttrekking*', 'veenweide*', 'bodemdaling', 'wateroverlast', 'waterberging*', 'gemaal', 'gemalen', 'watertekort*']),
  ('waterschap-zuivering', 'water_board', 'Zuivering', 'generic', ARRAY['zuivering*', 'rwzi', 'rwzi''s', 'awzi', 'rioolwater*', 'rioolwaterzuivering*', 'afvalwater*', 'slib*', 'riool', 'riolering']),
  ('waterschap-natuur', 'water_board', 'Natuur en biodiversiteit', 'generic', ARRAY['natuur', 'natuurgebied*', 'natuurbeheer*', 'natuurherstel', 'natuurvriendelijke oever*', 'natuurwaarden', 'biodiversiteit', 'ecologi*', 'vispassage*', 'vismigratie', 'oever*', 'maaibeheer', 'bermbeheer', 'berm', 'bermen', 'bijen', 'insect*', 'exoten', 'rivierkreeft*', 'muskusrat*', 'beverrat*', 'bever', 'bevers']),
  ('waterschap-landbouw', 'water_board', 'Landbouw', 'generic', ARRAY['landbouw*', 'boer', 'boeren', 'agrari*', 'veehouder*', 'mest*', 'bufferstro*', 'akkerrand*', 'perceel', 'percelen']),
  ('waterschap-wegen', 'water_board', 'Wegen en verkeer', 'generic', ARRAY['wegbeheer*', 'wegennet', 'wegdek', 'wegonderhoud', 'fietspad*', 'verkeersveiligheid', 'verkeer', 'verkeers*', 'snelheid*', 'rotonde*', 'brug', 'bruggen']),
  ('waterschap-belasting', 'water_board', 'Belasting en financiën', 'generic', ARRAY['belasting*', 'waterschapsbelasting*', 'tarief', 'tarieven', 'lastendruk', 'lastenstijging', 'kwijtschelding*', 'zuiveringsheffing*', 'watersysteemheffing*', 'heffing*', 'kostendekkend*', 'schuld', 'schulden']),
  ('waterschap-energie', 'water_board', 'Energie en klimaat', 'generic', ARRAY['energie*', 'zonnepark*', 'zonnepanel*', 'windmolen*', 'windturbine*', 'klimaat*', 'co2', 'uitstoot', 'duurzaamheid', 'verduurzam*', 'biogas', 'aquathermie', 'circulai*']),
  ('waterschap-bestuur', 'water_board', 'Bestuur en inwoners', 'generic', ARRAY['geborgd*', 'dijkgraaf', 'verkiezing*', 'democrati*', 'integriteit*', 'participatie*', 'transparan*']),

  ('waterschap-geborgde-zetels', 'water_board', 'Geborgde zetels', 'hot_topic', ARRAY['geborgde zetel*', 'geborgd*']),
  ('waterschap-pfas', 'water_board', 'PFAS', 'hot_topic', ARRAY['pfas', 'pfoa', 'genx', 'chemours']),
  ('waterschap-muskusratten', 'water_board', 'Muskusratten', 'hot_topic', ARRAY['muskusrat*', 'beverrat*']),
  ('waterschap-droogte', 'water_board', 'Droogte', 'hot_topic', ARRAY['droogte', 'verdroging', 'watertekort*', 'beregeningsverbod*', 'onttrekkingsverbod*']),
  ('waterschap-lasten', 'water_board', 'Hogere lasten', 'hot_topic', ARRAY['lastenstijging', 'lastendruk', 'belastingstijging', 'tariefstijging', 'lastenverzwaring', 'waterschapsbelasting*'])
ON CONFLICT (category_key) DO UPDATE
SET jurisdiction_kind = EXCLUDED.jurisdiction_kind,
    name = EXCLUDED.name,
    kind = EXCLUDED.kind,
    keywords = EXCLUDED.keywords,
    updated_at = now();
