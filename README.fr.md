# FRP Manager

Interface web et tableau de bord auto-hébergés pour [frp](https://github.com/fatedier/frp) : pilotez **frps** et **frpc** depuis le navigateur, au lieu d'éditer des fichiers TOML, de redémarrer des services systemd et de lire les journaux en SSH.

[![Licence](https://img.shields.io/github/license/Gogowwww/frp-manager)](LICENSE)
[![Release](https://img.shields.io/github/v/release/Gogowwww/frp-manager)](https://github.com/Gogowwww/frp-manager/releases)
![Plateforme](https://img.shields.io/badge/platform-Linux-blue)
[![Docker](https://img.shields.io/badge/image-ghcr.io-2496ED?logo=docker&logoColor=white)](https://github.com/users/Gogowwww/packages/container/package/frp-manager)
[![Site](https://img.shields.io/badge/site-frp--manager.org-0e9f6e)](https://frp-manager.org/fr/)
[![Plumber Score](https://score.getplumber.io/github.com/Gogowwww/frp-manager.svg)](https://score.getplumber.io/github.com/Gogowwww/frp-manager)

[English](README.md) · **Français** · [简体中文](README.zh.md)

![Tableau de bord de FRP Manager](.github/img/dashboard-fr.png)

## Démarrage rapide

**Avec apt** — après avoir ajouté le dépôt de FRP Manager une fois : `sudo apt install frp-manager`, puis `apt upgrade` pour les mises à jour ; voir [Installation avec apt](https://frp-manager.org/fr/docs/installation/#installation-avec-apt).

**Avec Docker Compose** — l'image contient frps et frpc, et le panel les lance lui-même (mode autonome, rien à installer sur la machine) :

```bash
curl -O https://raw.githubusercontent.com/Gogowwww/frp-manager/main/docker-compose.yml
docker compose up -d
```

Le panel écoute sur toutes les interfaces (`0.0.0.0:8765`) : allez sur `https://<adresse-du-serveur>:8765` et créez l'identifiant administrateur dès la première ouverture. Pour le limiter à la machine, réglez `bind_host` sur `127.0.0.1` (ou `FRP_MANAGER_HOST=127.0.0.1` avec Docker) ; voir [Accéder au panel depuis un autre poste](https://frp-manager.org/fr/docs/installation/#accéder-au-panel-depuis-un-autre-poste).

**Installation manuelle** — sur une machine sans apt ni Docker, le script télécharge le binaire de cette architecture et met en place le panel (un seul programme, sans dépendance), frp et leurs services systemd :

```bash
curl -fsSLO https://github.com/Gogowwww/frp-manager/releases/latest/download/install.sh
sudo bash install.sh
```

Une installation existante faite avec l'ancienne archive peut se mettre à jour depuis le panel tant que la première release sans zip est la dernière (elle porte une archive de transition unique), ou relancer cette commande une fois ; sa configuration est conservée. Pas encore prêt à installer ? La [démo en ligne](https://frp-manager.org/demo/) fait tourner la vraie interface avec des données fictives.

## Fonctionnalités

- **Tableau de bord** : détection automatique des services systemd frps/frpc, des binaires, des configurations et des conteneurs Docker, ou, avec Docker, frps et frpc lancés par le panel lui-même ; démarrer, arrêter, redémarrer, démarrage automatique ; état en direct par WebSocket, y compris les tunnels réellement établis côté serveur ; surnoms ; un service frps/frpc supprimé se réinstalle en un clic ; un ou plusieurs fichiers TOML complets peuvent devenir de nouvelles instances, avec un aperçu du serveur et des ports et un avertissement quand un nom de tunnel est déjà utilisé par un autre frpc sur le même serveur ; la configuration de chaque instance s'exporte en un clic.
- **Ports (frpc)** : liste lisible (`vps.example.net:25565 → 127.0.0.1:25565`) et éditeur guidé pour `tcp`, `udp`, `http`, `https`, `stcp`, `xtcp` et les visiteurs, avec options PROXY protocol, chiffrement et compression, le même port en TCP et en UDP d'un coup, et des [plages de ports](https://frp-manager.org/fr/docs/installation/#ports--tcp--udp-et-plages-de-ports) (`30000-30010`). Les réglages que l'éditeur ne gère pas sont conservés tels quels. Un port laissé sans numéro reçoit son port public du serveur ; le panel peut l'afficher, après confirmation, par le tableau de bord local de frpc (voir [SECURITY](.github/SECURITY.md), en anglais). Un tunnel peut être mis en pause sans être supprimé. Un port peut être déplacé vers une autre instance frpc, avec une liste de contrôle pare-feu/DNS/visiteurs.
- **Clients (frps)** : qui est connecté au serveur et quels ports chaque client héberge, lus depuis le tableau de bord de frps — que le panel active à votre place, en un clic et avec un mot de passe aléatoire, y compris pour un frps en conteneur. La latence aller-retour et la part des segments TCP retransmis de chaque client s’affichent à côté de son adresse.
- **Pare-feu (frps)** : règles « autoriser seulement » ou « bloquer » par adresse, réseau ou fournisseur entier (numéro d'AS), appliquées dans le noyau avec nftables avant le NAT de Docker ; connexions bloquées en temps réel ; listes communautaires facultatives.
- **Configuration** : réglages de frpc par sections, chaque champ affichant sa clé TOML ; les configurations sont vérifiées avant d'être écrites.
- **Journaux** : journal systemd, fichier de log, sortie de frps/frpc lancés par le panel ou conteneur Docker, en direct (WebSocket, repli SSE), avec filtre.
- **Notifications** : webhooks vers Discord, Slack, Telegram, ntfy, Gotify ou toute adresse (modèle JSON, signature HMAC) pour les instances arrêtées, les tunnels hors ligne, les adresses verrouillées et les mises à jour.
- **Mises à jour** : installation de frp en un clic avec vérification SHA-256, envoi manuel d'une archive vérifiée par sa somme SHA-256 publiée ou épinglée, mise à jour du panel en un clic.
- **Utilisateurs et permissions** : plusieurs comptes, chacun avec un rôle (administrateur, opérateur, lecteur) ou des permissions choisies une à une, éventuellement limités à certaines instances ; les changements s'appliquent aussitôt, sessions ouvertes comprises. Chaque compte règle son nom affiché et voit ses sessions ouvertes, pour en révoquer une ou déconnecter toutes les autres.
- **Connexion unique** : OpenID Connect (Keycloak, Authentik, Authelia, Zitadel, Google, Microsoft Entra…), avec des comptes préparés par e-mail ou créés à la première connexion, et des rôles tirés des groupes du fournisseur.
- **Passkeys** : connexion sans mot de passe, avec votre téléphone, votre ordinateur ou une clé de sécurité (empreinte, visage, code PIN) ; plusieurs passkeys par compte.
- **Interface** : thèmes clair et sombre, ordinateur et mobile, en français, en anglais et en chinois simplifié (d'après le navigateur, modifiable dans Réglages).

| Ports | Éditeur de port |
|:---:|:---:|
| ![Ports](.github/img/ports-fr.png) | ![Éditeur de port](.github/img/port-editor-fr.png) |
| **Journaux en direct** | **Réglages** |
| ![Journaux en direct](.github/img/logs-fr.png) | ![Réglages](.github/img/settings-fr.png) |

Les captures sont vérifiées par rapport à la dernière release : la CI échoue
si l'une est antérieure (`.github/workflows/readme-shots.yml`). Pour lancer le
contrôle localement : `node .github/scripts/check-readme-shots.cjs`.

## Pourquoi ce panel

frp est un binaire unique configuré par des fichiers TOML. Le piloter à la main fonctionne bien, mais la gestion au quotidien reste manuelle : éditer un fichier en SSH pour chaque nouveau port, redémarrer le bon service, vérifier quel port est déjà pris, retrouver le bon journal. FRP Manager garde ce modèle et ajoute une couche par-dessus :

| Tâche | frp à la main | FRP Manager |
|---|---|---|
| Ajouter ou modifier un tunnel | éditer `frpc.toml`, redémarrer frpc | formulaire guidé, TOML vérifié avant l'enregistrement, enregistrer et appliquer en un clic (rechargement à chaud quand frp le permet) |
| Voir ce qui est exposé | lire les configurations | liste des ports avec leur chemin, par client |
| Plusieurs instances frps/frpc | un service et un fichier par instance à suivre | détectées automatiquement, une carte chacune ; une nouvelle se crée depuis le tableau de bord, avec des ports libres |
| Filtrer qui atteint les ports de frps | écrire des règles nftables ou iptables | règles par IP, réseau ou AS, testées avant application |
| Suivre les journaux | `journalctl -fu frpc` en SSH | journaux en direct dans le navigateur |
| Mettre à jour frp | télécharger, vérifier, remplacer les binaires, redémarrer | un clic, SHA-256 vérifiée, services redémarrés |

Le panel ne remplace pas frp et ne change pas son format de configuration : les fichiers restent du TOML que vous pouvez toujours éditer à la main, et retirer le panel laisse frp fonctionner comme avant.

## Sécurité

Le panel contrôle des ports exposés et tourne en root : il est verrouillé par défaut.

- **Configuration initiale obligatoire** : aucune page ni route de l'API ne répond tant qu'aucun compte administrateur n'existe (mot de passe de 12 caractères ou plus).
- **Mot de passe haché** en argon2id ; les anciens hashs (scrypt, SHA-256) sont acceptés une fois puis rehachés automatiquement.
- **Écoute sur toutes les interfaces (`0.0.0.0`)** pour une nouvelle installation ; pour la limiter à la machine, réglez `bind_host` sur `127.0.0.1` (ou `FRP_MANAGER_HOST`).
- **Protection contre la force brute** : tentatives limitées par IP, avec un verrouillage croissant.
- **Moindre privilège** : chaque route de l'API et chaque WebSocket vérifie les permissions du compte ; un compte qui gère les utilisateurs ne peut pas accorder plus qu'il n'a, et seul un administrateur complet configure la connexion unique.
- **Passkeys (WebAuthn)** : ajoutées seulement après confirmation du mot de passe, vérification de l'utilisateur exigée, passkeys liées au domaine du panel, compteur de signatures contrôlé.
- **OpenID Connect** : flux « authorization code » avec PKCE, `state` et `nonce` ; émetteur, audience et expiration du jeton d'identité vérifiés ; comptes liés par fournisseur et sujet, ou par un e-mail vérifié par le fournisseur.
- **Durcissement web** : jeton CSRF sur chaque modification, cookies HttpOnly / SameSite=Lax / Secure, Content-Security-Policy, X-Frame-Options, Referrer-Policy.
- **Durcissement système** : aucune commande shell construite à partir d'une saisie, noms de services et de conteneurs sur liste blanche, configurations confinées aux dossiers de frp, extraction d'archives sécurisée.
- **Chaîne d'approvisionnement** : archives frp (téléchargées ou envoyées à la main) vérifiées par leur somme SHA-256 publiée ou épinglée ; mises à jour du panel vérifiées par leur somme SHA-256 et une signature Ed25519 détachée des sommes, dont la clé publique est embarquée dans le binaire ; miroirs tiers (ghproxy, ghfast, gh-proxy) désactivables, et quand github.com est injoignable, utilisés uniquement avec une somme obtenue depuis github.com ou épinglée dans le panel — jamais une somme servie par le miroir lui-même.

> **Avertissement Docker** : le mode autonome (`docker-compose.yml`) n'ajoute que la capacité `NET_ADMIN`, pour le pare-feu : qui contrôle le panel peut modifier les règles réseau de la machine. Rien de l'hôte n'est monté, et il n'y a ni mode `privileged` ni socket Docker. Lisez [la section Docker du guide d'installation](https://frp-manager.org/fr/docs/installation/#docker-et-portainer) avant de le déployer.

Modèle de menace et signalement des vulnérabilités : [SECURITY.md](.github/SECURITY.md) (en anglais).

## Documentation

- [Site du projet](https://frp-manager.org/fr/) : présentation, démo en ligne et toute la documentation
- [Installation, configuration et désinstallation](https://frp-manager.org/fr/docs/installation/) : prérequis, images Docker et leurs privilèges, versions et pré-releases, clés de configuration, plages de ports et TCP + UDP, reverse proxy, mot de passe perdu, structure des fichiers
- [Politique de sécurité](.github/SECURITY.md) (en anglais)
- [Journal des modifications](https://frp-manager.org/fr/docs/changelog/)

## Contribuer

Signalements de bugs, idées, traductions et pull requests sont les bienvenus : voir [CONTRIBUTING.md](.github/CONTRIBUTING.md) et le [code de conduite](.github/CODE_OF_CONDUCT.md) (en anglais). Des adresses à bloquer peuvent être partagées avec le bouton **Publier** du pare-feu ou sur la branche [`blocklists`](https://github.com/Gogowwww/frp-manager/tree/blocklists).

## Licence

[Apache 2.0](LICENSE).

## Remerciements

[fatedier/frp](https://github.com/fatedier/frp), le projet autour duquel ce panel est construit.

## Développement

Chaque nouvelle version sort d'abord en pré-release, pour être testée avant de devenir une release.

[![Star History Chart](https://api.star-history.com/chart?repos=Gogowwww/frp-manager&type=date&legend=bottom-right)](https://www.star-history.com/?repos=Gogowwww%2Ffrp-manager&type=date&legend=bottom-right)
