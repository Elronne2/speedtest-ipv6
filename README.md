# Speed Test IPv6

Un test de débit IPv6 à héberger chez soi, sur Proxmox VE : ping, gigue, débit descendant et montant, avec une jauge en direct.

![La page pendant un test](docs/capture.png)

## Installer sur Proxmox

Dans le shell de l'hôte Proxmox (en root) :

```bash
bash -c "$(curl -fsSL https://raw.githubusercontent.com/Elronne2/speedtest-ipv6/main/install.sh)"
```

Le script crée un conteneur LXC Debian non privilégié (2 cœurs, 512 Mo, 4 Go), y installe le speed test et affiche l'adresse à ouvrir, du type `http://[2a01:…]:8606/`.

Pour passer des options, ajoute `--` après la commande :

```bash
# Adresse IPv6 fixe
bash -c "$(curl -fsSL https://raw.githubusercontent.com/Elronne2/speedtest-ipv6/main/install.sh)" -- --ip6 2001:db8:1::50/64 --gw6 2001:db8:1::1

# Directement sur l'hôte, sans conteneur
bash -c "$(curl -fsSL https://raw.githubusercontent.com/Elronne2/speedtest-ipv6/main/install.sh)" -- --host

# Dans un conteneur Debian ou Ubuntu qui existe déjà (ici le 120)
bash -c "$(curl -fsSL https://raw.githubusercontent.com/Elronne2/speedtest-ipv6/main/install.sh)" -- --into 120
```

L'installation marche aussi sur un hôte sans IPv4. Le conteneur est alors créé en IPv6 seul.

`--help` liste toutes les options (stockage, pont, VLAN, port…).

| Action | Option |
| --- | --- |
| Mettre à jour le conteneur 120 | `--update 120` |
| Mettre à jour une installation `--host` | `--update-host` |
| Retirer une installation `--host` | `--uninstall-host` |
| Retirer le conteneur 120 | `pct stop 120 && pct destroy 120` |

## Les deux tests

- **Cet appareil** mesure la liaison entre ton navigateur et le serveur. Depuis chez toi, c'est ton réseau local ; depuis l'extérieur, c'est le trajet Internet jusqu'à ton serveur.
- **Le serveur** mesure la connexion IPv6 du serveur vers Internet, avec les serveurs publics de Cloudflare (`speed.cloudflare.com`). Un test échange environ 20 secondes de trafic à plein débit.

Les tests se font en IPv6 seulement. La page s'ouvre aussi en IPv4, pour donner le lien IPv6 à utiliser.

Le second test existe aussi en ligne de commande, sur la machine où il est installé :

```bash
speedtest6 run          # résultat lisible
speedtest6 run --json   # pour un script ou une supervision
```

## Exposer la page sur Internet

Il n'y a pas de mot de passe : toute personne qui atteint la page peut consommer ta bande passante. Une adresse IPv6 publique est joignable de partout si ton routeur ne filtre pas. Pour réserver la page à ton réseau, limite le port 8606 dans le pare-feu de Proxmox. Pour la rendre publique, `--no-wan` retire le test du serveur, et `-max-streams` (32 par défaut) limite le nombre de flux simultanés.

Place la page en accès direct plutôt que derrière un proxy : le proxy cacherait l'adresse du visiteur et fausserait la mesure.

## Méthode

Chaque sens dure 10 secondes sur plusieurs connexions en parallèle (5 depuis le navigateur, 6 depuis le serveur), avec des données aléatoires. Les 2 premières secondes sont exclues, le temps que TCP monte en régime. Le ping est la médiane de plusieurs allers-retours. Depuis le navigateur il passe par HTTP, donc il est un peu plus élevé qu'un `ping6`.

## Compiler

Go 1.19 ou plus récent, sans autre dépendance :

```bash
go build -o speedtest6 . && ./speedtest6 serve
```

Pour publier une version, change le fichier `VERSION` : GitHub Actions compile et crée la release. Les binaires du dernier état de `main` sont aussi dans la branche `bin`, que l'installateur utilise car elle est joignable en IPv6.

## Licence

MIT. Police Barlow sous licence OFL (`web/fonts/LICENSE.txt`). Projet indépendant, sans lien avec Ookla ni Cloudflare.
