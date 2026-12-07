---
id: agent
title: Agent
sidebar_position: 6
---

L'agent Wirety automatise la récupération de configuration et les rapports d'état.

## Responsabilités
- Inscription via token.
- Maintenir la configuration WireGuard à jour (poll / déclenchement WebSocket).
- Heartbeat : hostname, uptime, observation d'endpoint, horodatages.

## Options CLI
```bash
wirety-agent [options]

Options:
  -server string
        URL de base du serveur (sans / final)
        (env: SERVER_URL, défaut: http://localhost:8080)
  -token string
        Token d'inscription (obligatoire)
        (env: TOKEN)
  -config string
        Chemin vers le fichier de configuration WireGuard
        (env: WG_CONFIG_PATH)
  -apply string
        Méthode d'application : wg-quick|syncconf
        (env: WG_APPLY_METHOD, défaut: syncconf)
  -nat-interfaces string
        Liste d'interfaces NAT séparées par des virgules (env: NAT_INTERFACES)
        Défaut : détection automatique de toutes les interfaces de sortie depuis la table de routage
  -portal-url string
        URL de la page du portail captif
        (env: CAPTIVE_PORTAL_URL, défaut: <SERVER_URL>/captive-portal)
  -server-host string
        Remplace l'en-tête HTTP Host pour toutes les requêtes vers le serveur
        (env: SERVER_HOST, défaut: dérivé de l'URL -server)
        Utile pour accéder au serveur Wirety par IP derrière un reverse proxy
        qui route par hostname (ex. SERVER_URL=http://10.0.0.7 SERVER_HOST=wirety.internal)
  -skip-tls-verify
        Désactive la vérification du certificat TLS pour les connexions au serveur
        (env: SKIP_TLS_VERIFY, défaut: false)
        À utiliser uniquement si le serveur utilise un certificat auto-signé ou signé par une CA interne
        que l'hôte de l'agent ne peut pas vérifier. Ne jamais utiliser en production avec des certificats publics.
  -log-level string
        Verbosité des logs : trace|debug|info|warn|error|fatal
        (env: LOG_LEVEL, défaut: info)
  -log-format string
        Format de sortie des logs : text|json
        (env: LOG_FORMAT, défaut: text)
  -audit-log
        Émet des événements d'audit sur stdout, au format de -log-format
        (env: AUDIT_LOG, défaut: false)
  -jump-host-ports string
        Jump peer : ports de cet hôte que les peers authentifiés peuvent
        joindre via le tunnel, ex. 22/tcp,9100 (env: JUMP_HOST_PORTS, défaut : aucun)
        Voir « Services de l'hôte jump » ci-dessous
```

## Exemple d'utilisation
```bash
# Lancer l'agent — les interfaces NAT sont détectées automatiquement depuis la table de routage
export TOKEN=<ENROLLMENT_TOKEN>
export SERVER_URL=https://wirety.example.com
wirety-agent

# Interfaces NAT explicites (jump peer avec sortie internet + VLAN privé)
wirety-agent -server https://wirety.example.com -token <TOKEN> -nat-interfaces ens2,ens6

# Équivalent en variables d'environnement
export NAT_INTERFACES=ens2,ens6
wirety-agent

# Accéder au serveur par IP (sans DNS) avec en-tête Host pour le routage reverse proxy
wirety-agent -server http://10.0.0.7 -server-host wirety.internal -token <TOKEN>

# Équivalent en variables d'environnement
export SERVER_URL=http://10.0.0.7
export SERVER_HOST=wirety.internal
wirety-agent

# Reverse proxy avec certificat auto-signé (désactiver la vérification TLS)
wirety-agent \
  -server https://10.0.0.1 \
  -server-host wirety.internal \
  -portal-url https://wirety.internal/captive-portal \
  -skip-tls-verify \
  -token <TOKEN>

# Logs JSON structurés au niveau debug (utile avec des agrégateurs comme Loki / Datadog)
wirety-agent -log-format json -log-level debug

# Sortie minimale en production (avertissements et erreurs uniquement)
wirety-agent -log-level warn

# Activer le log d'audit avec le fonctionnement normal
wirety-agent -audit-log -log-format json

# Équivalent en variables d'environnement
export LOG_FORMAT=json
export LOG_LEVEL=debug
export AUDIT_LOG=true
wirety-agent
```

## Reverse Proxy / Accès sans DNS (`SERVER_HOST`)

Lorsque le serveur Wirety est déployé dans un réseau privé derrière un reverse proxy et qu'aucun DNS interne n'est disponible, l'agent peut atteindre le serveur par IP tout en envoyant le bon en-tête `Host` pour que le proxy route la requête.

```bash
# Sans DNS : connexion à 10.0.0.7:80, mais envoi de "Host: wirety.internal"
# pour que Nginx / Caddy / Traefik route la requête vers le backend Wirety.
wirety-agent \
  -server http://10.0.0.7 \
  -server-host wirety.internal \
  -token <TOKEN>
```

C'est équivalent à :
```bash
curl http://10.0.0.7/api/v1/agent/resolve \
  -H "Host: wirety.internal" \
  -H "Authorization: Bearer <TOKEN>"
```

Le remplacement `SERVER_HOST` est appliqué à **toutes** les connexions sortantes de l'agent :
- Résolution initiale du token (`/api/v1/agent/resolve`)
- Connexion WebSocket (`/api/v1/ws`)
- Création de token du portail captif (`/api/v1/captive-portal/token`)

### Isolation vhost du portail captif

Quand le serveur est en HTTPS, les peers non authentifiés l'atteignent via le **proxy SNI** de l'agent, qui ne laisse passer que les noms d'hôte de Wirety : les autres hôtes virtuels partageant l'IP:port du serveur (reverse proxy / ingress partagé) restent inaccessibles tant que le peer ne s'est pas authentifié. Les noms autorisés sont `SERVER_HOST`, l'hôte de `SERVER_URL` et celui de `CAPTIVE_PORTAL_URL` (les IP sont ignorées), plus l'hôte de l'issuer OIDC transmis par le serveur.

Un `SERVER_URL` en IP brute convient tant qu'un nom d'hôte est connu via `SERVER_HOST` ou `CAPTIVE_PORTAL_URL` :

```bash
# Se connecte à 10.0.0.7 ; seul "wirety.internal" est joignable avant authentification
wirety-agent -server https://10.0.0.7 -server-host wirety.internal -token <TOKEN>
```

Avec un serveur en HTTP simple, ou si aucun nom d'hôte n'est connu, il n'y a rien sur quoi filtrer : tous les hôtes virtuels de l'IP:port du serveur sont joignables avant authentification (l'agent journalise un avertissement). Consultez la documentation du portail captif pour les détails.

## Services de l'hôte jump (`JUMP_HOST_PORTS`)

Sur un jump peer, l'agent filtre ce que les peers atteignent **sur l'hôte jump lui-même** via le tunnel — son IP WireGuard, ou n'importe laquelle de ses adresses jointe par le tunnel. Les policies ne couvrent pas ce cas : elles régissent ce qui est routé *à travers* le jump. Les chaînes `WIRETY_INPUT` / `WIRETY6_INPUT`, accrochées dans `INPUT` pour la seule interface WireGuard, autorisent :

| Qui | Ce qu'il atteint sur l'hôte jump |
|-----|----------------------------------|
| Tout peer | DNS (53), portail captif (80), HTTPS 443 (répondu par un reset pour que les navigateurs échouent vite), proxy SNI (`HTTPS_PROXY_PORT`), le serveur Wirety s'il tourne sur l'hôte jump, ping |
| Peers authentifiés | Ce qui précède, plus les ports listés dans `JUMP_HOST_PORTS` |

Tout le reste arrivant par le tunnel pour l'hôte jump — `sshd`, exporters, bases de données — est rejeté (DROP).

```bash
# SSH sur le jump pour les peers authentifiés
wirety-agent -server https://wirety.example.com -token <TOKEN> -jump-host-ports 22/tcp

# Plusieurs entrées : port[/proto] ou début-fin[/proto], tcp par défaut
JUMP_HOST_PORTS=22,9100/tcp,60000-61000/udp
```

Une valeur invalide arrête l'agent au démarrage. Comme pour le trafic routé, chaque paquet est vérifié par rapport à l'authentification : quand le peer est déconnecté (session expirée, révoquée, changement de réseau), sa session SSH vers le jump est coupée. `sshd` authentifie toujours l'utilisateur : restreignez-y qui peut se connecter (`AllowGroups`, clés).

:::caution Mise à jour
Avant ce filtre, tous les services de l'hôte jump étaient joignables via le tunnel. Si vous administrez le jump via le VPN, définissez `JUMP_HOST_PORTS=22/tcp` en mettant l'agent à jour. Ce qui joint l'hôte jump via le tunnel sans authentification au portail captif (par exemple un serveur de monitoring enrôlé comme peer qui interroge l'IP WireGuard du jump) doit passer par le réseau privé.
:::

### Éviter de se bloquer l'accès

- **Seule l'interface WireGuard est filtrée.** L'agent ne modifie jamais la politique de `INPUT` et ne touche pas aux autres interfaces : le SSH vers le jump depuis le réseau privé (VPC, via un bastion), son interface publique ou la console du cloud continue de fonctionner quoi qu'il arrive côté tunnel. Gardez ce chemin ouvert dans vos security groups : c'est l'accès de secours.
- **Via le tunnel, le SSH exige une authentification au portail captif.** Tant que le serveur Wirety ou l'IdP est indisponible, personne ne peut s'authentifier : passez par le réseau privé.
- **Lever le filtre à la main** (depuis le bastion ou la console), jusqu'à la prochaine synchronisation du pare-feu par l'agent — arrêtez l'agent avant pour qu'il reste levé :

  ```bash
  iptables -D INPUT -i wg0 -j WIRETY_INPUT
  ip6tables -D INPUT -i wg0 -j WIRETY6_INPUT
  ```

## Détection des interfaces NAT

Sur les jump peers, l'agent ajoute une règle `MASQUERADE` pour chaque interface de sortie afin que le trafic forwardé soit correctement NATé, quelle que soit l'interface sélectionnée par la table de routage pour une destination donnée.

Par défaut, l'agent **détecte automatiquement toutes les interfaces de sortie** en analysant la table de routage (`ip route show`) et en conservant chaque interface qui :
- Possède une adresse IPv4
- N'est pas loopback (`lo`)
- N'est pas l'interface WireGuard elle-même

Cela signifie qu'un jump peer disposant à la fois d'un lien internet (`ens2`) et d'une interface VLAN privé (`ens6`) recevra automatiquement `MASQUERADE` sur les deux, permettant aux peers d'atteindre les ressources derrière l'une ou l'autre interface.

Utilisez `NAT_INTERFACES` pour remplacer la détection automatique si elle capture des interfaces indésirables :

```bash
# NAT uniquement via l'interface VLAN privé
export NAT_INTERFACES=ens6
```

## Prérequis de l'hôte
| Exigence | Raison |
|----------|--------|
| Kernel/module WireGuard | Création de l'interface |
| curl / bibliothèques TLS | Requêtes d'inscription |
| Permissions suffisantes | Configurer l'interface réseau, exécuter iptables |
| Port 80 libre sur l'IP de l'interface WireGuard | Le serveur HTTP du portail captif s'attache à `<wg-ip>:80` (il n'y a pas de listener HTTPS — le `:443` non authentifié est coupé par iptables, non intercepté) |
| Module kernel `nf_conntrack` | Correspondance d'état conntrack dans les règles pare-feu du portail captif |
| Port 3129 libre sur l'IP de l'interface WireGuard | Proxy SNI pour les peers non authentifiés (serveur HTTPS uniquement ; modifiable via `HTTPS_PROXY_PORT`) |

L'agent appelle `modprobe nf_conntrack` automatiquement au démarrage (et `nft_compat` sur les systèmes `iptables-nft`). Ces modules sont inclus avec le kernel sur toutes les distributions grand public et ne nécessitent pas d'installation manuelle. Si l'un d'eux est indisponible, l'agent journalise un avertissement et continue.

**Ubuntu 26.04 et suivantes :** le paquet `apparmor` confine `/usr/bin/wg-quick` et `/usr/bin/wg`, y compris dans les conteneurs, qui partagent la politique AppArmor de l'hôte. L'image Docker de l'agent installe ces outils dans `/usr/local/bin`, que ces profils ne visent pas (les images plus anciennes échouent avec `wg-quick: line 11: /usr/bin/readlink: Permission denied`). Avec l'agent installé directement sur l'hôte, les profils n'autorisent que les configurations WireGuard sous `/etc/wireguard` : garder le `WG_CONFIG_PATH` par défaut, ou autoriser votre chemin dans `/etc/apparmor.d/local/wg-quick` et `/etc/apparmor.d/local/wg`.

## Journalisation

L'agent utilise [zerolog](https://github.com/rs/zerolog) pour la journalisation structurée. Le niveau et le format sont tous deux configurables via un flag CLI ou une variable d'environnement — le flag a la priorité.

### `LOG_LEVEL`

Contrôle quelles entrées de log sont émises.

| Valeur | Quand l'utiliser |
|--------|-----------------|
| `trace` | Débogage approfondi au niveau protocole (très verbeux) |
| `debug` | Développement et tests d'intégration |
| `info` | Fonctionnement normal en production *(défaut)* |
| `warn` | Avertissements et erreurs uniquement |
| `error` | Erreurs et événements fatals uniquement |
| `fatal` | Silencieux sauf en cas de crash |

### `LOG_FORMAT`

| Valeur | Sortie | Quand l'utiliser |
|--------|--------|-----------------|
| `text` | Sortie console colorée et lisible par l'humain *(défaut)* | Développement local, accès direct au terminal |
| `json` | Un objet JSON par ligne | Agrégateurs de logs (Loki, Datadog, Elastic, etc.) |

**Exemple `text` :**
```
2:47PM INF websocket connected url=wss://wirety.example.com/api/v1/ws
2:47PM INF DNS server starting addr=10.255.0.1:53
```

**Exemple `json` :**
```json
{"level":"info","time":1744563600,"message":"websocket connected","url":"wss://wirety.example.com/api/v1/ws"}
{"level":"info","time":1744563600,"message":"DNS server starting","addr":"10.255.0.1:53"}
```

:::tip Recommandation pour la production
Utilisez `LOG_FORMAT=json` et `LOG_LEVEL=info` en production afin que les lignes de log soient analysables par les machines et puissent être ingérées sans règles de parsing supplémentaires.
:::

## Sécurité
- Le token est utilisé uniquement lors de l'inscription ; l'authentification éphémère est utilisée ensuite.
- Les clés privées sont générées côté serveur ; l'agent reçoit uniquement les données publiques et de configuration.
- Le blocage ACL empêche l'agent de recevoir des mises à jour (mise en quarantaine).

## Données de heartbeat
| Champ | Description |
|-------|-------------|
| hostname | Hostname système rapporté |
| uptime | Secondes depuis le démarrage |
| endpoint | Endpoint public détecté |
| last_seen | Horodatage serveur |

## Évolutions futures
- Rotation automatique des clés.
- Émission de métriques (Prometheus).
